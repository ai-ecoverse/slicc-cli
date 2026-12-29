//go:build !windows

package integration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
)

const leaseJobClientTag = "v2.8.0"

var leaseJobClientPins = map[string]string{
	"linux-amd64":  "32433f51f21c1cbe5c1a5268a5e49a5989ab64153f015b70c8c610cfe75ff723",
	"linux-arm64":  "8b7753fd7ea744c31d1d77e9a7d0abe78008aefe95a6307bc3b77e7563e5088b",
	"darwin-arm64": "1d7fe3012cdc6a69767c0b0f89e7a09cdbad51789c4ece36b04f534422281fb5",
	"darwin-amd64": "058e574eb696fd83e25a82b82fb8cfc173021384035e368cd1eeb557567e20a9",
}

func leaseJobClient(t *testing.T) string {
	t.Helper()
	asset := runtime.GOOS + "-" + runtime.GOARCH
	want, ok := leaseJobClientPins[asset]
	if !ok {
		t.Skipf("no released playwright-cli for %s", asset)
	}
	url := "https://github.com/ai-ecoverse/slicc-cdp/releases/download/" + leaseJobClientTag + "/playwright-cli-" + asset
	var last error
	for attempt := 1; attempt <= 4; attempt++ {
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		res, err := http.DefaultClient.Do(req)
		var body []byte
		if err == nil {
			body, err = io.ReadAll(io.LimitReader(res.Body, 64<<20))
			_ = res.Body.Close()
			if err == nil && res.StatusCode != http.StatusOK {
				err = fmt.Errorf("status %d", res.StatusCode)
			}
		}
		cancel()
		if err == nil {
			sum := sha256.Sum256(body)
			if hex.EncodeToString(sum[:]) != want {
				t.Fatalf("playwright-cli %s %s does not match its pinned digest", leaseJobClientTag, asset)
			}
			path := filepath.Join(t.TempDir(), "playwright-cli")
			if err := os.WriteFile(path, body, 0o755); err != nil {
				t.Fatal(err)
			}
			return path
		}
		last = err
		time.Sleep(time.Duration(attempt) * 2 * time.Second)
	}
	t.Fatalf("download playwright-cli %s: %v", leaseJobClientTag, last)
	return ""
}

func jobLog(t *testing.T, log *syncBuffer, re *regexp.Regexp) []string {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if m := re.FindStringSubmatch(log.String()); m != nil {
			return m
		}
	}
	t.Fatalf("the launcher never printed %s\n%s", re, log.String())
	return nil
}

func TestLeaseJobJourney(t *testing.T) {
	leaseJobJourney(t, binary, leaseJobClient(t))
}

func leaseJobJourney(t *testing.T, bin, client string) {
	t.Helper()
	var foreign atomic.Int64
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "other.example.test") {
			foreign.Add(1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if c, err := r.Cookie("session"); err == nil && c.Value == "synthetic-owner" {
			fmt.Fprint(w, "<h1>Signed in as synthetic owner</h1><p>Invoice 1042 paid</p>")
			return
		}
		fmt.Fprint(w, "<h1>Please sign in</h1>")
	}))
	t.Cleanup(site.Close)
	spki := sha256.Sum256(site.Certificate().RawSubjectPublicKeyInfo)
	owner := launchBrowserOn(t, 0, "--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "--host-resolver-rules=MAP other.example.test 127.0.0.1", "--no-proxy-server")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	err := owner.client.Call(ctx, "", "Storage.setCookies", map[string]any{"cookies": []map[string]any{{"name": "session", "value": "synthetic-owner", "url": site.URL, "secure": true, "httpOnly": true, "sameSite": "Strict"}}}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	hub := newJobHub(t)
	dir, err := os.MkdirTemp("/tmp", "sl-job-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMPDIR", dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	env := overrideEnv(configEnv(t), map[string]string{"SLICC_NO_TELEMETRY": "1", "SLICC_NO_UPDATE_CHECK": "1"})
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

	jobArgs := []string{"lease", "job", "--allow", site.URL, "--for", "5m"}
	if bin == binary {
		env = overrideEnv(env, map[string]string{"SLICC_LEASE_HUB": hub.srv.URL})
	} else {
		jobArgs = append(jobArgs, "--hub", hub.srv.URL)
	}
	job := exec.Command(bin, jobArgs...)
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
	jobLog(t, log, regexp.MustCompile(`Broker SHA-256 fingerprint: $`))
	if !strings.HasPrefix(log.String(), "This is a cooperative tool, not an OS sandbox") {
		t.Fatalf("no cooperative notice first:\n%s", log.String())
	}
	review := jobLog(t, log, regexp.MustCompile(`(?m)^slicc lease review (--to jkt:[A-Za-z0-9_-]{43} --allow (\S+) --for 5m)$`))
	if review[2] != site.URL {
		t.Fatalf("review line scope %q, want %q", review[2], site.URL)
	}
	launcherPin := jobLog(t, log, regexp.MustCompile(`Launcher SHA-256 fingerprint: ([0-9a-f]{64})\n`))[1]
	if hub.created() != 0 {
		t.Fatal("the launcher dialed the hub before the broker pin")
	}

	call := func(args ...string) (string, string, int) {
		t.Helper()
		sock := jobLog(t, log, regexp.MustCompile(`Job socket: SLICC_LEASE_JOB=(\S+)\n`))[1]
		cmd := exec.Command(bin, append([]string{"lease", "exec", "--", client}, args...)...)
		cmd.Env = overrideEnv(env, map[string]string{"SLICC_LEASE_JOB": sock})
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		t.Logf("playwright-cli %s -> exit %d stdout %q stderr %q", strings.Join(args, " "), code, stdout.String(), stderr.String())
		return stdout.String(), stderr.String(), code
	}
	refused := func(reason string, args ...string) {
		t.Helper()
		out, errOut, code := call(args...)
		if code != 1 || out != "" || !strings.Contains(errOut, `"reason":"`+reason+`"`) {
			t.Fatalf("%v: want %s, got exit %d stdout %q stderr %q", args, reason, code, out, errOut)
		}
	}

	p := startTTYBin(t, bin, env, append([]string{"lease", "review"}, strings.Fields(review[1])...)...)
	if bin == binary {
		p.wait(t, 0, "Local browser address")
		p.keys(t, "\x1b[200~"+owner.endpoint+"\x1b[201~\r")
		screen := p.wait(t, 0, "Requester’s pairing reply (hidden)")
		pins := regexp.MustCompile("[0-9a-f]{64}").FindAllString(screen, -1)
		if len(pins) == 0 {
			t.Fatal("wizard did not show the broker code")
		}
		if _, err := io.WriteString(toJob, pins[len(pins)-1]+"\n"); err != nil {
			t.Fatal(err)
		}
		reply := jobLog(t, log, regexp.MustCompile(`Pairing reply \(private; send to the owner\): (slicc-pair-v1:\S+)\n`))[1]
		refused("E_PENDING", "--lease", "L1", "snapshot")
		p.keys(t, "\x1b[200~"+reply+"\x1b[201~\r")
		p.wait(t, 0, "Allow for 5 minutes")
		p.keys(t, "\r")
		refused("E_PENDING", "--lease", "L1", "goto", site.URL+"/invoice")
		p.keys(t, "a")
		jobLog(t, log, regexp.MustCompile("Approved: lease L1"))
	} else {
		p.wait(t, 0, "literal loopback HTTP origin:")
		p.keys(t, owner.endpoint+"\n")
		p.wait(t, 0, "Local link label:")
		p.keys(t, "job\n")
		p.wait(t, 0, coldHubPrompt)
		p.keys(t, hub.srv.URL+"\n")
		m := preDialPin.FindStringSubmatch(p.wait(t, 0, coldRequesterPrompt))
		if m == nil {
			t.Fatal("review printed no broker fingerprint")
		}
		if _, err := io.WriteString(toJob, m[2]+"\n"); err != nil {
			t.Fatal(err)
		}
		p.keys(t, launcherPin+"\n")
		p.wait(t, 0, "Paste the requester's join URL here (hidden; a Seven shows it under Network → Link a device):")
		join := jobLog(t, log, regexp.MustCompile(`Join URL for the owner's hidden prompt \(a reusable bearer; give it to the owner only\): (\S+)\n`))[1]
		refused("E_PENDING", "--lease", "L1", "snapshot")
		p.keys(t, join+"\n")
		p.wait(t, 0, "type REVIEW:")
		jobLog(t, log, regexp.MustCompile(`Pending owner review: request [A-Za-z0-9_-]{24}\.`))
		refused("E_PENDING", "--lease", "L1", "goto", site.URL+"/invoice")
		p.keys(t, "REVIEW\n")
		p.wait(t, 0, "Type APPROVE")
		p.keys(t, "APPROVE\n")
		p.wait(t, 0, "Approved for 5m0s")
	}
	jti := jobLog(t, log, regexp.MustCompile(`Approved: lease L1 is broker lease ([A-Za-z0-9_-]+) until \S+\. The owner revokes it with: slicc lease revoke ([A-Za-z0-9_-]+)\n`))
	if jti[1] != jti[2] {
		t.Fatal("the revoke hint names another lease")
	}

	if out, errOut, code := call("--lease", "L1", "goto", site.URL+"/invoice"); code != 0 || out != "OK\n" {
		t.Fatalf("goto: exit %d %q %q", code, out, errOut)
	}
	for i := range 2 {
		var out string
		for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			var code int
			if out, _, code = call("--lease", "L1", "snapshot"); code == 0 && strings.Contains(out, "Signed in as synthetic owner") {
				break
			}
		}
		if !strings.Contains(out, "Signed in as synthetic owner") || !strings.Contains(out, "Invoice 1042 paid") {
			t.Fatalf("snapshot %d under the lease: %q", i+1, out)
		}
	}
	refused("E_SCOPE", "--lease", "L1", "goto", "https://other.example.test/invoice")
	refused("E_UNSUPPORTED", "--lease", "L1", "fill", "e1", "note")
	refused("E_UNSUPPORTED", "--lease", "L1", "click", "e1")
	if foreign.Load() != 0 {
		t.Fatal("an out-of-scope goto reached the site")
	}
	if bin == binary {
		p.wait(t, 0, "Revoke access now")
		p.keys(t, "r")
		p.exit(t, 0, 10*time.Second)
		if !strings.Contains(p.text(), "○ revoked") || !strings.Contains(p.text(), "No further reads.") {
			t.Fatal("missing revoke confirmation")
		}
	} else {
		revoke := exec.Command(bin, "lease", "revoke", jti[1])
		revoke.Env = env
		if b, err := revoke.CombinedOutput(); err != nil {
			t.Fatalf("revoke: %v %s", err, b)
		}
	}
	refused("E_REVOKED", "--lease", "L1", "snapshot")
	refused("E_REVOKED", "--lease", "L1", "goto", site.URL+"/invoice")
	t.Logf("lease-job-journey approved=%s snapshots=2 scope=E_SCOPE revoked=E_REVOKED", jti[1])
}
