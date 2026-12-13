package browser

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const DefaultLaunchTimeout = 120 * time.Second

const SlowLaunchAfter = 10 * time.Second

var ErrAlreadyRunning = errors.New("already running")

var ErrLeftRunning = errors.New("left running")

var ErrCloseUnverified = errors.New("closure not verified")

type LaunchOptions struct {
	Options
	Profile       string
	URL           string
	Headless      bool
	ExtraArgs     []string
	NoSevenFlags  bool
	Kill          bool
	LaunchTimeout time.Duration
	Slow          func(elapsed time.Duration)
}

type Browser struct {
	Installed    Installed
	Profile      string
	ProfileDir   string
	CDP          string
	WebSocketURL string
	PID          int

	cmd       *exec.Cmd
	mainPID   int
	done      chan struct{}
	waitErr   error
	stderr    *tailBuffer
	closeMu   sync.Mutex
	closeErr  error
	closed    bool
	six       bool
	mark      string
	viaOpen   bool
	stale     []byte
	staleAt   os.FileInfo
	started   time.Time
	processes func(context.Context) ([]byte, error)
	endpoint  *Endpoint
}

func (b *Browser) DialURL() string {
	if b.endpoint == nil {
		return b.WebSocketURL
	}
	return b.endpoint.DialURL()
}

func (b *Browser) Endpoint() *Endpoint {
	if b.endpoint == nil {
		return nil
	}
	ep := *b.endpoint
	return &ep
}

func (b *Browser) found(ep *Endpoint) {
	b.CDP, b.WebSocketURL, b.endpoint = ep.CDP, ep.WebSocketURL, ep
}

func (b *Browser) Done() <-chan struct{} {
	return b.done
}

func (b *Browser) Err() error {
	select {
	case <-b.done:
		return b.waitErr
	default:
		return nil
	}
}

var SevenSwitches = slices.Clone(catalog.Seven.Switches)

var SevenDisabledFeatures = slices.Clone(catalog.Seven.DisabledFeatures)

var disableFeatures = catalog.Launch.DisableFeaturesFlag

const disableBlinkFeatures = "--disable-blink-features="

var SevenDisabledBlinkFeatures = []string{"AutomationControlled"}

const enableFeatures = "--enable-features="

var EnabledFeatures = []string{"ForceForegroundPriorityForAllTabs"}

var ChromiumSwitches = []string{"--silent-debugger-extension-api"}

func ChromiumArgs(profileDir, startURL string, headless, sevenFlags bool, extra []string) []string {
	return chromiumArgs(profileDir, startURL, headless, sevenFlags, Throwaway(profileDir), extra)
}

func SixChromiumArgs(profileDir, startURL string, headless, sevenFlags bool, extra []string) []string {
	return chromiumArgs(profileDir, startURL, headless, sevenFlags, false, extra)
}

func chromiumArgs(profileDir, startURL string, headless, sevenFlags, throwaway bool, extra []string) []string {
	args := make([]string, 0, len(catalog.Launch.ChromiumArgs)+len(ThrowawaySwitches)+len(SevenSwitches)+len(extra)+6)
	for _, a := range catalog.Launch.ChromiumArgs {
		args = append(args, strings.ReplaceAll(a, "{profile}", profileDir))
	}
	args = append(args, enableFeatures+strings.Join(EnabledFeatures, ","))
	args = append(args, ChromiumSwitches...)
	if throwaway {
		args = append(args, ThrowawaySwitches...)
	}
	if sevenFlags {
		args = append(args, SevenSwitches...)
		args = append(args, disableFeatures+strings.Join(SevenDisabledFeatures, ","))
		args = append(args, disableBlinkFeatures+strings.Join(SevenDisabledBlinkFeatures, ","))
	}
	if headless {
		args = append(args, catalog.Launch.Headless)
	}
	args = append(args, extra...)
	for _, flag := range []string{enableFeatures, disableFeatures, disableBlinkFeatures} {
		args = mergeFeatures(args, flag)
	}
	if startURL != "" {
		args = append(args, startURL)
	}
	return args
}

func mergeFeatures(args []string, flag string) []string {
	var features []string
	seen := map[string]bool{}
	at := -1
	out := make([]string, 0, len(args))
	for _, a := range args {
		v, ok := strings.CutPrefix(a, flag)
		if !ok {
			out = append(out, a)
			continue
		}
		if at < 0 {
			at = len(out)
			out = append(out, "")
		}
		for _, f := range strings.Split(v, ",") {
			if f = strings.TrimSpace(f); f != "" && !seen[f] {
				seen[f] = true
				features = append(features, f)
			}
		}
	}
	if at < 0 {
		return out
	}
	if len(features) == 0 {
		return append(out[:at], out[at+1:]...)
	}
	out[at] = flag + strings.Join(features, ",")
	return out
}

func ElectronArgs(port int, extra []string) []string {
	return append([]string{strings.ReplaceAll(catalog.Launch.Electron.PortFlag, "{port}", strconv.Itoa(port))}, extra...)
}

func spawnCommand(in Installed, args []string, profileDir string, headless bool) (string, []string) {
	switch {
	case in.Via == "flatpak":
		pre := []string{"run"}
		if profileDir != "" {
			pre = append(pre, "--filesystem="+profileDir)
		}
		pre = append(pre, in.Package)
		return in.Executable, append(pre, args...)
	case runtime.GOOS == "darwin" && strings.HasSuffix(in.Path, ".app") && !headless:
		return "/usr/bin/open", append([]string{"-n", "-W", "-a", in.Path, "--args"}, args...)
	default:
		return in.Executable, args
	}
}

const LaunchMarkFlag = "--slicc-launch="

func viaOpen(name string) bool {
	return strings.HasSuffix(name, "/open")
}

func spawnMarked(in Installed, chromium []string, profileDir string, headless bool) (string, []string, string, error) {
	if name, _ := spawnCommand(in, nil, profileDir, headless); !viaOpen(name) {
		name, args := spawnCommand(in, chromium, profileDir, headless)
		return name, args, "", nil
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", nil, "", err
	}
	mark := LaunchMarkFlag + hex.EncodeToString(nonce[:])
	name, args := spawnCommand(in, append([]string{mark}, chromium...), profileDir, headless)
	return name, args, mark, nil
}

func Launch(ctx context.Context, in Installed, lo LaunchOptions) (*Browser, error) {
	if lo.LaunchTimeout <= 0 {
		lo.LaunchTimeout = DefaultLaunchTimeout
	}
	if in.Engine == EngineElectron {
		return launchElectron(ctx, in, lo)
	}
	dir, err := ProfileDir(lo.Options, in, lo.Profile)
	if err != nil {
		return nil, err
	}
	if o := lo.withDefaults(); newSixMatcher(o.platform(runtime.GOOS), true).unsafeToPrepare(dir) {
		return nil, ErrSixDir
	}
	var sites []string
	if !lo.NoSevenFlags {
		sites = SevenSites(lo.Origins)
	}
	if err := prepareProfile(dir, sites); err != nil {
		return nil, err
	}
	name, args, mark, err := spawnMarked(in, ChromiumArgs(dir, lo.URL, lo.Headless, !lo.NoSevenFlags, lo.ExtraArgs), dir, lo.Headless)
	if err != nil {
		return nil, err
	}
	b, err := start(in, name, args)
	if err != nil {
		return nil, err
	}
	b.mark = mark
	b.ProfileDir = dir
	b.Profile = filepath.Base(dir)
	b.processes = lo.Processes
	ctx, cancel := context.WithTimeout(ctx, lo.LaunchTimeout)
	defer cancel()
	if err := b.waitActivePort(ctx, lo); err != nil {
		return nil, b.abortWith(err)
	}
	b.claim(profileOwner(dir))
	return b, nil
}

func (b *Browser) claim(owner int) {
	if b.mark == "" {
		if owner > 0 {
			b.mainPID = owner
		}
		b.PID = b.mainPID
		return
	}
	pids, err := markedPIDs(b.mark, b.groupPID(), b.processes)
	if err == nil && len(pids) == 1 && (owner <= 0 || owner == pids[0]) {
		b.mainPID = pids[0]
	}
	b.PID = b.mainPID
}

func launchElectron(ctx context.Context, in Installed, lo LaunchOptions) (*Browser, error) {
	if in.DebugSupport == DebugDisabled {
		return nil, fmt.Errorf("%s blocks remote debugging", in.Name)
	}
	if findProcess(ctx, in.Executable) > 0 {
		if !lo.Kill {
			return nil, fmt.Errorf("%s is %w; quit it first, or use --kill to restart it with remote debugging", in.Name, ErrAlreadyRunning)
		}
		if err := stopRunning(ctx, in); err != nil {
			return nil, err
		}
	}
	port, err := electronPort()
	if err != nil {
		return nil, err
	}
	name, args, mark, err := spawnMarked(in, ElectronArgs(port, lo.ExtraArgs), "", false)
	if err != nil {
		return nil, err
	}
	b, err := start(in, name, args)
	if err != nil {
		return nil, err
	}
	b.mark = mark
	b.processes = lo.Processes
	ctx, cancel := context.WithTimeout(ctx, lo.LaunchTimeout)
	defer cancel()
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	if err := b.waitVersion(ctx, lo, candidate{base: base, source: SourceFlag}); err != nil {
		return nil, b.abortWith(err)
	}
	b.claim(0)
	return b, nil
}

func start(in Installed, name string, args []string) (*Browser, error) {
	cmd := exec.Command(name, args...)
	tail := &tailBuffer{max: 4096}
	cmd.Stdout, cmd.Stderr = tail, tail
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", in.Name, err)
	}
	b := &Browser{Installed: in, cmd: cmd, done: make(chan struct{}), stderr: tail, started: time.Now(), viaOpen: viaOpen(name)}
	if !viaOpen(name) {
		b.mainPID = cmd.Process.Pid
	}
	go func() {
		b.waitErr = cmd.Wait()
		close(b.done)
	}()
	return b, nil
}

func (b *Browser) exitError(what string) error {
	how := "exited"
	if s := b.cmd.ProcessState; s != nil && s.Exited() {
		how = fmt.Sprintf("exited with code %d", s.ExitCode())
	} else if b.waitErr != nil {
		how = "exited (" + b.waitErr.Error() + ")"
	}
	msg := strings.TrimSpace(b.stderr.String())
	if msg == "" {
		msg = "no output"
	}
	return fmt.Errorf("%s %s after %s, before %s; its output: %s", b.Installed.Name, how, b.elapsed(), what, msg)
}

func (b *Browser) elapsed() time.Duration {
	return time.Since(b.started).Round(100 * time.Millisecond)
}

type slowNotice struct {
	report func(time.Duration)
	next   time.Time
	start  time.Time
}

func newSlowNotice(start time.Time, report func(time.Duration)) *slowNotice {
	return &slowNotice{report: report, start: start, next: start.Add(SlowLaunchAfter)}
}

func (n *slowNotice) check(now time.Time) {
	if n.report == nil || now.Before(n.next) {
		return
	}
	n.report(n.next.Sub(n.start))
	for !now.Before(n.next) {
		n.next = n.next.Add(SlowLaunchAfter)
	}
}

func (b *Browser) stillRunning(ctx context.Context, what string) error {
	return fmt.Errorf("%s is still running after %s but %s: %w", b.Installed.Name, b.elapsed(), what, ctx.Err())
}

func (b *Browser) waitActivePort(ctx context.Context, lo LaunchOptions) error {
	o := lo.withDefaults()
	client := o.httpClient()
	slow := newSlowNotice(b.started, lo.Slow)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if port, ws, err := b.freshActivePort(); err == nil {
			c := candidate{base: "http://127.0.0.1:" + strconv.Itoa(port), wsPath: ws, source: SourceActivePort, dir: b.ProfileDir, six: b.six}
			if ep, err := probeCandidate(ctx, client, c, o); err == nil && !ep.WSOnly {
				b.found(ep)
				return nil
			}
		}
		select {
		case <-b.done:
			return b.exitError("writing " + ActivePortFile)
		case <-ctx.Done():
			if b.six {
				return b.stillRunning(ctx, "has not written "+ActivePortFile+" in SLICC six's profile")
			}
			return b.stillRunning(ctx, "has not written "+filepath.Join(b.ProfileDir, ActivePortFile))
		case now := <-tick.C:
			slow.check(now)
		}
	}
}

func sameFile(a, b os.FileInfo) bool {
	return a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (b *Browser) freshActivePort() (int, string, error) {
	name := filepath.Join(b.ProfileDir, ActivePortFile)
	if b.staleAt != nil {
		info, err := os.Stat(name)
		if err != nil {
			return 0, "", err
		}
		if sameFile(info, b.staleAt) {
			return 0, "", errors.New("stale")
		}
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return 0, "", err
	}
	if b.stale != nil && bytes.Equal(data, b.stale) {
		return 0, "", errors.New("stale")
	}
	port, ws, ok := ParseActivePort(string(data))
	if !ok {
		return 0, "", errors.New("malformed")
	}
	return port, ws, nil
}

func (b *Browser) waitVersion(ctx context.Context, lo LaunchOptions, c candidate) error {
	o := lo.withDefaults()
	client := o.httpClient()
	slow := newSlowNotice(b.started, lo.Slow)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if ep, err := probeCandidate(ctx, client, c, o); err == nil {
			b.found(ep)
			return nil
		}
		select {
		case <-b.done:
			return b.exitError("its CDP port answered")
		case <-ctx.Done():
			return b.stillRunning(ctx, "has no CDP on "+c.base)
		case now := <-tick.C:
			slow.check(now)
		}
	}
}

func (b *Browser) abort() {
	select {
	case <-b.done:
		if b.viaOpen {
			if b.mainPID != b.groupPID() {
				signalTree(0, b.mainPID, true)
			}
			return
		}
	default:
	}
	signalTree(b.groupPID(), b.mainPID, true)
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
	}
}

func (b *Browser) abortWith(err error) error {
	b.abort()
	if b.mainPID != 0 {
		return err
	}
	left, terr := b.killStrays(appSettle, appGiveUp)
	switch {
	case len(left) > 0:
		return fmt.Errorf("%w; %w: %s is still running as process %v", err, ErrLeftRunning, b.Installed.Name, left)
	case terr != nil:
		return fmt.Errorf("%w; %w: couldn't verify that %s closed (%v)", err, ErrCloseUnverified, b.Installed.Name, terr)
	}
	return err
}

const (
	appSettle   = 3 * time.Second
	closeSettle = 500 * time.Millisecond
	appGiveUp   = 15 * time.Second
)

func (b *Browser) killStrays(settle, giveUp time.Duration) ([]int, error) {
	start := time.Now()
	quiet := start.Add(settle)
	var failed error
	for {
		pids, err := markedPIDs(b.mark, b.groupPID(), b.processes)
		if err != nil {
			failed = err
		}
		for _, pid := range pids {
			signalTree(0, pid, true)
		}
		if len(pids) > 0 {
			quiet = time.Now().Add(settle)
		}
		if now := time.Now(); now.After(quiet) || now.Sub(start) > giveUp {
			left, err := markedPIDs(b.mark, b.groupPID(), b.processes)
			if err != nil {
				failed = err
			}
			return left, failed
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func markedPIDs(mark string, skip int, table func(context.Context) ([]byte, error)) ([]int, error) {
	if mark == "" {
		return nil, errors.New("no launch mark to find its processes by")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if table == nil {
		table = processTable
	}
	out, err := table(ctx)
	if err != nil {
		return nil, fmt.Errorf("process list: %w", err)
	}
	var pids []int
	for _, c := range processCommands(out, runtime.GOOS == "windows", os.Getpid()) {
		if c.pid > 1 && c.pid != skip && slices.Contains(strings.Fields(c.cmd), mark) && pidAlive(c.pid) && !slices.Contains(pids, c.pid) {
			pids = append(pids, c.pid)
		}
	}
	return pids, nil
}

func (b *Browser) groupPID() int {
	if b.cmd == nil || b.cmd.Process == nil {
		return 0
	}
	return b.cmd.Process.Pid
}

func (b *Browser) Close(ctx context.Context) error {
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	if b.closed {
		return b.closeErr
	}
	b.closed = true
	b.closeErr = b.shutdown(ctx)
	return b.closeErr
}

func (b *Browser) shutdown(ctx context.Context) error {
	if b.mark != "" && b.mainPID == 0 {
		return b.stopMarked()
	}
	if b.exited() {
		return nil
	}
	if dial := b.DialURL(); dial != "" {
		if cdpBrowserCall(ctx, dial, "Browser.close", 2*time.Second) == nil && b.waitExit(ctx, 5*time.Second) {
			return nil
		}
	}
	signalTree(b.groupPID(), b.mainPID, false)
	if b.waitExit(ctx, 3*time.Second) {
		return nil
	}
	signalTree(b.groupPID(), b.mainPID, true)
	if b.waitExit(ctx, 3*time.Second) {
		return nil
	}
	return fmt.Errorf("%s (pid %d) did not exit", b.Installed.Name, b.mainPID)
}

func (b *Browser) stopMarked() error {
	select {
	case <-b.done:
	default:
		signalTree(b.groupPID(), 0, true)
	}
	left, err := b.killStrays(closeSettle, appGiveUp)
	switch {
	case len(left) > 0:
		return fmt.Errorf("%w: %s is still running as process %v", ErrLeftRunning, b.Installed.Name, left)
	case err != nil:
		return fmt.Errorf("%w: couldn't verify that %s closed (%v)", ErrCloseUnverified, b.Installed.Name, err)
	}
	return nil
}

func (b *Browser) Exited() bool {
	return b.exited()
}

func (b *Browser) exited() bool {
	select {
	case <-b.done:
		return b.mainPID == 0 || !pidAlive(b.mainPID)
	default:
		return false
	}
}

func (b *Browser) waitExit(ctx context.Context, d time.Duration) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if b.exited() {
			return true
		}
		select {
		case <-ctx.Done():
			return b.exited()
		case <-deadline.C:
			return b.exited()
		case <-tick.C:
		}
	}
}

func electronPort() (int, error) {
	for port := catalog.Launch.Electron.MinPort; port <= 65535; port++ {
		if slices.Contains(catalog.Launch.Electron.ReservedPorts, port) {
			continue
		}
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		_ = l.Close()
		return port, nil
	}
	return 0, errors.New("no free local port for remote debugging")
}

type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
