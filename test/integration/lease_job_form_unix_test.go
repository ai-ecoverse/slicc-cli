//go:build !windows

package integration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
)

func TestLeaseJobSubmitsTheApprovedForm(t *testing.T) {
	client := leaseJobClient(t)
	posts := make(chan string, 4)
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Method == http.MethodPost && r.URL.Path == "/notes" {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
			posts <- string(body)
			fmt.Fprint(w, "<h1>Note saved</h1>")
			return
		}
		fmt.Fprint(w, `<h1>Account</h1><a href="/close">Close account</a><form method="post" action="/search"><label>Note<input name="note"></label><button>Submit</button></form><form method="post" action="/notes"><label>Comment <textarea name="comment"></textarea></label><button>Add comment</button></form>`)
	}))
	t.Cleanup(site.Close)
	spki := sha256.Sum256(site.Certificate().RawSubjectPublicKeyInfo)
	owner := launchBrowserOn(t, 0, "--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "--no-proxy-server")
	hub := newJobHub(t)
	dir, err := os.MkdirTemp("/tmp", "sl-form-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMPDIR", dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	env := overrideEnv(configEnv(t), map[string]string{"SLICC_NO_TELEMETRY": "1", "SLICC_NO_UPDATE_CHECK": "1", "SLICC_LEASE_HUB": hub.srv.URL})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		rows, _ := ctl.ListLocal(ctx)
		for _, row := range rows {
			if row.Status != nil && row.Status.PID == row.PID {
				_, _ = ctl.Send(ctx, row.Path, ctl.OpStop)
			}
		}
	})
	job := exec.Command(binary, "lease", "job", "--allow", site.URL, "--for", "5m")
	job.Env = env
	log := &syncBuffer{}
	job.Stdout, job.Stderr = log, log
	toJob, err := job.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := job.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = job.Process.Signal(syscall.SIGINT)
		reap(t, job, "lease job")
		t.Logf("launcher:\n%s", log.String())
	})

	form := site.URL + "/notes"
	review := jobLog(t, log, regexp.MustCompile(`(?m)^slicc lease review (--to jkt:\S+ --allow \S+ --for 5m)$`))[1]
	p := startTTYBin(t, binary, env, append([]string{"lease", "review", "--ordinary-form", form}, strings.Fields(review)...)...)
	p.wait(t, 0, "Local browser address")
	p.keys(t, "\x1b[200~"+owner.endpoint+"\x1b[201~\r")
	pins := regexp.MustCompile("[0-9a-f]{64}").FindAllString(p.wait(t, 0, "Requester’s pairing reply (hidden)"), -1)
	if len(pins) == 0 {
		t.Fatal("wizard did not show the broker code")
	}
	if _, err := io.WriteString(toJob, pins[len(pins)-1]+"\n"); err != nil {
		t.Fatal(err)
	}
	p.keys(t, "\x1b[200~"+jobLog(t, log, regexp.MustCompile(`Pairing reply \(private; send to the owner\): (slicc-pair-v1:\S+)\n`))[1]+"\x1b[201~\r")
	screen := p.wait(t, 0, "Allow for 5 minutes")
	for _, want := range []string{"Allow this requester to read the page and submit one form?", form, "fill one Note or Comment field and submit this form once", "No other clicks or typing"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("the review does not show %q:\n%s", want, screen)
		}
	}
	p.keys(t, "a")
	jobLog(t, log, regexp.MustCompile("Approved: lease L1"))
	p.wait(t, 0, "One submit to "+form)

	sock := jobLog(t, log, regexp.MustCompile(`Job socket: SLICC_LEASE_JOB=(\S+)\n`))[1]
	call := func(args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(binary, append([]string{"lease", "exec", "--", client, "--lease", "L1"}, args...)...)
		cmd.Env = overrideEnv(env, map[string]string{"SLICC_LEASE_JOB": sock})
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		t.Logf("playwright-cli %s -> exit %d stdout %q stderr %q", strings.Join(args, " "), cmd.ProcessState.ExitCode(), stdout.String(), stderr.String())
		return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
	}
	ok := func(args ...string) {
		t.Helper()
		if out, errOut, code := call(args...); code != 0 || out != "OK\n" {
			t.Fatalf("%v: exit %d %q %q", args, code, out, errOut)
		}
	}
	refused := func(reason string, args ...string) {
		t.Helper()
		if out, errOut, code := call(args...); code != 1 || out != "" || !strings.Contains(errOut, `"reason":"`+reason+`"`) {
			t.Fatalf("%v: want %s, got exit %d stdout %q stderr %q", args, reason, code, out, errOut)
		}
	}
	reads := func(re string) []string {
		t.Helper()
		var out string
		for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			out, _, _ = call("snapshot")
			if m := regexp.MustCompile(re).FindStringSubmatch(out); m != nil {
				return m
			}
		}
		t.Fatalf("no snapshot matched %s: %q", re, out)
		return nil
	}
	ok("goto", site.URL+"/account")
	page := reads(`(?s)- link "Close account" \[(e\d+)\].*- textbox "Note" \[(e\d+)\].*- textbox "Comment" \[(e\d+)\].*This lease's form: fill (e\d+), then take a new snapshot`)
	link, otherField, field := page[1], page[2], page[3]
	if page[4] != field {
		t.Fatalf("the snapshot offers %s, not the approved form's field %s", page[4], field)
	}
	refused("E_SCOPE", "click", link)
	reads("This lease's form: fill " + field + ",")
	refused("E_SCOPE", "fill", otherField, "to another address")
	reads("This lease's form: fill " + field + ",")
	ok("fill", field, "from the agent")
	button := reads(`This lease's form: click (e\d+) to submit it once`)[1]
	if _, errOut, code := call("click", button); code != 0 && !strings.Contains(errOut, "E_OUTCOME_UNKNOWN") {
		t.Fatalf("click: exit %d %s", code, errOut)
	}
	select {
	case body := <-posts:
		if body != "comment=from+the+agent" {
			t.Fatalf("posted %q", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the form was not posted")
	}
	reads(`(?s)Note saved.*This lease has used its one submit\.`)
	ok("goto", site.URL+"/account")
	reads(`(?s)Account.*This lease has used its one submit\.`)
	refused("E_SCOPE", "fill", field, "again")
	refused("E_SCOPE", "click", button)
	p.keys(t, "r")
	p.exit(t, 0, 10*time.Second)
	refused("E_REVOKED", "fill", field, "after revoke")
	if len(posts) != 0 {
		t.Fatal("the form was posted again")
	}
}
