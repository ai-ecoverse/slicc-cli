package integration

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	coneA = "hR7cZ2mVq9LwX4eN1sKj0A"
	coneB = "Bq81fT0aWc3Zr6YpL2nXkg"
	coneC = "c9QmZt4LhV0sE7aRw1KpNy"
)

const twoCones = `[{id: '` + coneA + `', name: 'main', status: 'running', queued: 2, busy: true}, {id: '` + coneB + `', name: 'research', status: 'idle', queued: 0}]`

func agentOps(st agentState) []string {
	var out []string
	for _, o := range st.Opens {
		out = append(out, o.Op)
	}
	return out
}

func newConeSeven(t *testing.T, cones string) *localSeven {
	t.Helper()
	s := newLocalSeven(t)
	s.p.agentDo("configure({busy: true})")
	s.p.agentDo("cones(" + cones + ", {shown: '" + coneA + "'})")
	return s
}

func TestAgentsConesListsThemReadOnly(t *testing.T) {
	s := newConeSeven(t, twoCones)
	pr := s.run(t, nil, "agents", "--cones")
	if code := pr.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimRight(pr.stdout.String(), "\n"), "\n")
	want := []string{
		"ID                      NAME      STATUS   QUEUED  SHOWN",
		coneA + "  main      running  2       *",
		coneB + "  research  idle     0       ",
	}
	if len(lines) != 3+1 || !strings.HasPrefix(lines[0], "seven on sliccy.test: 2 cones (reported ") {
		t.Fatalf("stdout:\n%s", pr.stdout.String())
	}
	for i, w := range want {
		if strings.TrimRight(lines[i+1], " ") != strings.TrimRight(w, " ") {
			t.Fatalf("line %d %q, want %q", i+1, lines[i+1], w)
		}
	}
	pr = s.run(t, nil, "agents", "--cones", "--json")
	if code := pr.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("--json: exit %d", code)
	}
	var doc struct {
		Schema int    `json:"schema"`
		Event  string `json:"event"`
		Shown  string `json:"shown"`
		Cones  []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"cones"`
		ReceivedAt string `json:"receivedAt"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(pr.stdout.String())), &doc); err != nil {
		t.Fatalf("not one JSON line: %q", pr.stdout.String())
	}
	if doc.Schema != 1 || doc.Event != "cones" || doc.Shown != coneA || len(doc.Cones) != 2 || doc.Cones[1].Name != "research" || doc.ReceivedAt == "" {
		t.Fatalf("doc %+v", doc)
	}
	st := s.p.agent()
	if ops := agentOps(st); strings.Join(ops, ",") != "cones,cones" {
		t.Fatalf("ops %v", ops)
	}
	if st.Shown != coneA || len(st.Prompts) != 0 || len(st.ConePrompts) != 0 {
		t.Fatalf("listing changed seven: %+v", st)
	}
	pr = s.run(t, nil, "agents", "--cones", "--watch")
	if code := pr.wait(t, 30*time.Second); code != 2 {
		t.Fatalf("--cones --watch: exit %d", code)
	}
}

func TestPromptReachesAnIdleConeWhileTheShownOneIsBusy(t *testing.T) {
	s := newConeSeven(t, twoCones)
	pr := s.run(t, nil, "prompt", "--cone", "research", "--reject", "lease", "a", "browser")
	if code := pr.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := pr.stdout.String(); got != "ok from research\n" {
		t.Fatalf("stdout %q", got)
	}
	if !strings.Contains(pr.stderr.String(), "slicc: on cone research ("+coneB+")") {
		t.Fatalf("stderr doesn't name the target: %q", pr.stderr.String())
	}
	st := s.p.agent()
	if len(st.ConePrompts) != 1 || st.ConePrompts[0] != (conePrompt{Cone: coneB, Text: "lease a browser", WhenBusy: "reject"}) {
		t.Fatalf("cone prompts %+v", st.ConePrompts)
	}
	if len(st.Prompts) != 0 || st.Log != 0 || !st.Busy || st.Shown != coneA {
		t.Fatalf("the shown cone was touched: %+v", st)
	}
	if ops := agentOps(st); strings.Join(ops, ",") != "cones,prompt" {
		t.Fatalf("ops %v", ops)
	}
	if open := st.Opens[1]; open.Cone != coneB || open.TextLength != 0 || open.Length != len("lease a browser") {
		t.Fatalf("the prompt's OPEN %+v", open)
	}

	pr = s.run(t, nil, "prompt", "--json", "--cone", coneB[:8], "again")
	if code := pr.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("--json: exit %d", code)
	}
	first := strings.SplitN(pr.stdout.String(), "\n", 2)[0]
	if first != `{"t":"cone","id":"`+coneB+`","name":"research"}` {
		t.Fatalf("first line %q", first)
	}
	if !strings.Contains(pr.stdout.String(), `"delta":"ok from research"`) || !strings.Contains(pr.stdout.String(), `{"t":"end","reason":"stop"}`) {
		t.Fatalf("stdout %q", pr.stdout.String())
	}
}

func TestPromptConeSelectorsThatMatchNothingOrMany(t *testing.T) {
	dup := `[{id: '` + coneA + `', name: 'main', status: 'running', queued: 0, busy: true}, {id: '` + coneB + `', name: 'research', status: 'idle', queued: 0}, {id: '` + coneC + `', name: 'research', status: 'idle', queued: 0}]`
	s := newConeSeven(t, dup)
	cases := []struct {
		sel, stderr string
	}{
		{"research", `2 cones match "research" (` + coneB + `, ` + coneC + `); give the id of one`},
		{"zzzzzzzzzzzzzzzzzzzzzz", `no cone "zzzzzzzzzzzzzzzzzzzzzz" in this SLICC instance (slicc agents --cones lists them)`},
		{"hR7c", `no cone "hR7c" in this SLICC instance`},
	}
	for _, c := range cases {
		pr := s.run(t, nil, "prompt", "--cone", c.sel, "hi")
		if code := pr.wait(t, 60*time.Second); code != 1 || !strings.Contains(pr.stderr.String(), c.stderr) {
			t.Fatalf("%s: exit %d, stderr %q", c.sel, code, pr.stderr.String())
		}
	}
	st := s.p.agent()
	if ops := agentOps(st); strings.Join(ops, ",") != "cones,cones,cones" {
		t.Fatalf("a prompt went out: %v", ops)
	}
	pr := s.run(t, nil, "prompt", "--cone", "", "hi")
	if code := pr.wait(t, 30*time.Second); code != 2 {
		t.Fatalf("an empty --cone: exit %d", code)
	}
}

func TestPromptConeOnAPeerWithoutTargeting(t *testing.T) {
	s := newLocalSeven(t)
	s.p.agentDo("configure({busy: true})")
	pr := s.run(t, nil, "prompt", "--cone", "research", "hi")
	if code := pr.wait(t, 60*time.Second); code != 1 || !strings.Contains(pr.stderr.String(), "this SLICC instance can't list or address its cones; update it") {
		t.Fatalf("exit %d, stderr %q", code, pr.stderr.String())
	}
	pr = s.run(t, nil, "agents", "--cones")
	if code := pr.wait(t, 60*time.Second); code != 1 || !strings.Contains(pr.stderr.String(), "this SLICC instance can't list or address its cones") {
		t.Fatalf("agents --cones: exit %d, stderr %q", code, pr.stderr.String())
	}
	st := s.p.agent()
	if ops := agentOps(st); strings.Join(ops, ",") != "cones,cones" || len(st.Prompts) != 0 {
		t.Fatalf("ops %v, prompts %q", ops, st.Prompts)
	}

	s.p.agentDo("cones(" + twoCones + ", {shown: '" + coneA + "', echo: false})")
	pr = s.run(t, nil, "prompt", "--cone", "research", "hi")
	if code := pr.wait(t, 60*time.Second); code != 1 || !strings.Contains(pr.stderr.String(), "this SLICC instance didn't confirm the cone; nothing was sent to it") {
		t.Fatalf("no echo: exit %d, stderr %q", code, pr.stderr.String())
	}
	st = s.p.agent()
	if len(st.ConePrompts) != 0 || len(st.Prompts) != 0 {
		t.Fatalf("the text reached seven: %+v", st)
	}
	ab := s.run(t, nil, "abort", "--cone", "research")
	if code := ab.wait(t, 60*time.Second); code != 1 || !strings.Contains(ab.stderr.String(), "didn't confirm the cone it aborted") {
		t.Fatalf("abort without an echo: exit %d, stderr %q", code, ab.stderr.String())
	}

	s.p.agentDo("cones(" + twoCones + ", {shown: '" + coneA + "', reset: 'EOPNOTSUPP: cone targeting is not supported'})")
	w := s.run(t, nil, "watch", "--cone", "research")
	if code := w.wait(t, 60*time.Second); code != 1 || !strings.Contains(w.stderr.String(), "this SLICC instance can't list or address its cones") {
		t.Fatalf("watch on EOPNOTSUPP: exit %d, stderr %q", code, w.stderr.String())
	}
	s.p.agentDo("cones(" + twoCones + ", {shown: '" + coneA + "', reset: 'EOPNOTSUPP: the agent is not running'})")
	pr = s.run(t, nil, "prompt", "--cone", "research", "hi")
	if code := pr.wait(t, 60*time.Second); code != 1 || !strings.Contains(pr.stderr.String(), "the agent is not running") {
		t.Fatalf("agent not running: exit %d, stderr %q", code, pr.stderr.String())
	}
	if st := s.p.agent(); st.Watches != 0 || st.ConeWatches != 0 || len(st.Prompts) != 0 || len(st.ConePrompts) != 0 {
		t.Fatalf("something went out: %+v", st)
	}
}

func TestPromptConeAccessDenied(t *testing.T) {
	s := newConeSeven(t, `[{id: '`+coneA+`', name: 'main', status: 'idle', queued: 0}, {id: '`+coneB+`', name: 'private', status: 'idle', queued: 0, denied: true}]`)
	pr := s.run(t, nil, "prompt", "--cone", "private", "hi")
	if code := pr.wait(t, 60*time.Second); code != 3 || !strings.Contains(pr.stderr.String(), "this device may not reach that cone") {
		t.Fatalf("denied cone: exit %d, stderr %q", code, pr.stderr.String())
	}
	s.p.agentDo("configure({allow: false})")
	for _, verb := range [][]string{{"agents", "--cones"}, {"prompt", "--cone", "main", "hi"}} {
		pr = s.run(t, nil, verb[0], verb[1:]...)
		if code := pr.wait(t, 60*time.Second); code != 3 {
			t.Fatalf("%v: exit %d, stderr %q", verb, code, pr.stderr.String())
		}
	}
	if st := s.p.agent(); len(st.ConePrompts) != 0 || len(st.Prompts) != 0 {
		t.Fatalf("a prompt got through: %+v", st)
	}
}

func TestPromptConeBusyRejects(t *testing.T) {
	s := newConeSeven(t, twoCones)
	pr := s.run(t, nil, "prompt", "--cone", "main", "--reject", "hi")
	if code := pr.wait(t, 60*time.Second); code != 1 || !strings.Contains(pr.stderr.String(), "busy") {
		t.Fatalf("exit %d, stderr %q", code, pr.stderr.String())
	}
	if st := s.p.agent(); len(st.ConePrompts) != 0 {
		t.Fatalf("cone prompts %+v", st.ConePrompts)
	}
}

func TestWaitAndAbortTargetACone(t *testing.T) {
	s := newConeSeven(t, twoCones)
	pr := s.run(t, nil, "wait", "--cone", "research", "--timeout", "20s")
	if code := pr.wait(t, 60*time.Second); code != 0 || !strings.Contains(pr.stderr.String(), "SLICC is idle") {
		t.Fatalf("wait: exit %d, stderr %q", code, pr.stderr.String())
	}
	ab := s.run(t, nil, "abort", "--cone", coneB)
	if code := ab.wait(t, 60*time.Second); code != 0 || !strings.Contains(ab.stderr.String(), "nothing was running") {
		t.Fatalf("abort: exit %d, stderr %q", code, ab.stderr.String())
	}
	st := s.p.agent()
	if st.Aborts != 0 || len(st.ConeAborts) != 1 || st.ConeAborts[0] != coneB || !st.Busy {
		t.Fatalf("aborts %d, cone aborts %v, busy %v", st.Aborts, st.ConeAborts, st.Busy)
	}
	for _, o := range st.Opens {
		if (o.Op == "watch" || o.Op == "abort") && o.Cone != coneB {
			t.Fatalf("an untargeted %s: %+v", o.Op, o)
		}
	}
}

func TestWatchFollowsATargetedCone(t *testing.T) {
	s := newConeSeven(t, twoCones)
	w := s.run(t, nil, "watch", "--json", "--cone", "research")
	s.p.waitAgent(t, "a cone watch", func(st agentState) bool { return st.ConeWatches == 1 })
	pr := s.run(t, nil, "prompt", "--cone", "research", "hello")
	if code := pr.wait(t, 60*time.Second); code != 0 {
		t.Fatalf("prompt: exit %d", code)
	}
	w.waitFor(t, w.stdout, `"delta":"ok from research"`, 30*time.Second)
	if st := s.p.agent(); st.Watches != 0 || st.Log != 0 || st.ConeWatches != 1 {
		t.Fatalf("the shown cone was watched or written: %+v", st)
	}
	if err := interrupt(w.cmd); err != nil {
		t.Fatal(err)
	}
	if code := w.wait(t, 30*time.Second); code != 0 {
		t.Fatalf("watch: exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(w.stdout.String()), "\n")
	if lines[0] != `{"t":"cone","id":"`+coneB+`","name":"research"}` || !strings.HasPrefix(lines[1], `{"t":"opened"`) {
		t.Fatalf("stdout:\n%s", w.stdout.String())
	}
}
