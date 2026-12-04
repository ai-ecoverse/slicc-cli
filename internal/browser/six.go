package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

const SixProfile = "six"

var (
	TierSix   = catalog.Rank.Tiers.Six
	sixInfo   = catalog.Profiles.Six
	sixNameRE = regexp.MustCompile("(?i)" + catalog.Profiles.SixProfilePattern)
)

var ErrSixBusy = errors.New("six's Chrome is using this profile, and slicc can't reach its debugging port; close it, or use --browser/--profile to pick another")

var ErrSixDir = errors.New("that profile is SLICC six's Chrome profile, which slicc never prepares; use --profile six to use it in place")

var ErrSixMissing = errors.New("SLICC six's Chrome profile doesn't exist; start SLICC six once, or pick another --profile")

type Six struct {
	Dir   string
	Label string
	Port  int
	Home  bool
}

func ParseSixProfile(s string) (int, bool, error) {
	if s == SixProfile {
		return 0, true, nil
	}
	rest, ok := strings.CutPrefix(s, SixProfile+":")
	if !ok {
		return 0, false, nil
	}
	port, err := strconv.Atoi(rest)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != rest {
		return 0, true, fmt.Errorf("--profile %s: the port after six: must be 1-65535", s)
	}
	return port, true, nil
}

func SixLabel(port int) string {
	if port == 0 || port == sixInfo.DefaultPort {
		return SixProfile
	}
	return SixProfile + ":" + strconv.Itoa(port)
}

func (p platform) sixRoot() string {
	return p.sixRootFrom(true)
}

func (p platform) sixRoots() []string {
	return uniqueStrings([]string{p.sixRootFrom(true), p.sixRootFrom(false)})
}

func (p platform) sixRootFrom(useEnv bool) string {
	r := sixInfo.Roots.Linux
	switch p.goos {
	case "darwin":
		r = sixInfo.Roots.MacOS
	case "windows":
		r = sixInfo.Roots.Windows
	}
	base, set := "", false
	if useEnv && r.Base.Env != "" {
		base, set = p.lookupenv(r.Base.Env)
	}
	if !set {
		base = p.join(append([]string{p.home}, r.Base.Home...)...)
	}
	root := p.join(append([]string{base}, r.Path...)...)
	if p.goos == runtime.GOOS && !filepath.IsAbs(root) {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}
	return root
}

func (p platform) sixEnvDir() string {
	return strings.TrimSpace(p.getenv(sixInfo.UserDataDirEnv))
}

func sixName(port int) string {
	if port == 0 || port == sixInfo.DefaultPort {
		return sixInfo.DefaultName
	}
	return sixInfo.DefaultName + strings.ReplaceAll(sixInfo.PortSuffix, "{port}", strconv.Itoa(port))
}

func (p platform) sixDir(port int) string {
	if d := p.sixEnvDir(); d != "" {
		return d
	}
	return p.join(p.sixRoot(), sixName(port))
}

func SixRootFor(goos string, o Options) string {
	o = o.withDefaults()
	return o.platform(goos).sixRoot()
}

func SixProfileDirFor(goos string, o Options, port int) string {
	o = o.withDefaults()
	return o.platform(goos).sixDir(port)
}

func SixProfileFor(o Options, port int) Six {
	return Six{Dir: SixProfileDirFor(runtime.GOOS, o, port), Label: SixLabel(port), Port: port}
}

func sixPort(name string) (int, bool) {
	if !sixNameRE.MatchString(name) {
		return 0, false
	}
	rest := name[len(sixInfo.DefaultName):]
	if rest == "" {
		return 0, true
	}
	n, err := strconv.Atoi(strings.TrimLeft(rest, "-"))
	if err != nil {
		return 0, false
	}
	return n, true
}

func FindSixProfiles(o Options) []Six {
	if !discoveryFor(o).profiles {
		return nil
	}
	o = o.withDefaults()
	p := o.platform(runtime.GOOS)
	if d := p.sixEnvDir(); d != "" {
		if isDir(d) {
			return []Six{{Dir: d, Label: SixProfile}}
		}
		return nil
	}
	var out []Six
	for _, d := range p.sixRootDirs() {
		port, _ := sixPort(filepath.Base(d))
		out = append(out, Six{Dir: d, Label: SixLabel(port), Port: port})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

func (p platform) sixRootDirs() []string {
	root := p.sixRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !sixNameRE.MatchString(e.Name()) {
			continue
		}
		if d := filepath.Join(root, e.Name()); isDir(d) {
			out = append(out, d)
		}
	}
	return out
}

func (p platform) sixDirs() []string {
	dirs := p.sixRootDirs()
	if d := p.sixEnvDir(); d != "" && isDir(d) {
		dirs = append(dirs, d)
	}
	return dirs
}

type sixMatcher struct {
	on    bool
	roots []string
	dirs  []string
	live  []string
	ids   []os.FileInfo
}

func newSixMatcher(p platform, on bool) sixMatcher {
	if !on {
		return sixMatcher{}
	}
	m := sixMatcher{on: true}
	var dirs []string
	if d := p.sixEnvDir(); d != "" {
		dirs = append(dirs, d)
	}
	for _, root := range p.sixRoots() {
		m.roots = append(m.roots, resolvedPath(root))
		dirs = append(dirs, p.join(root, sixInfo.DefaultName))
		dirs = append(dirs, dirsIn(root)...)
	}
	for _, d := range uniqueStrings(dirs) {
		r := resolvedPath(d)
		m.dirs = append(m.dirs, r)
		if _, err := os.Lstat(d); !errors.Is(err, os.ErrNotExist) {
			m.live = append(m.live, r)
		}
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			m.ids = append(m.ids, fi)
		}
	}
	return m
}

func dirsIn(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if sixNameRE.MatchString(e.Name()) {
			out = append(out, filepath.Join(root, e.Name()))
		}
	}
	return out
}

func under(child, parent string) bool {
	c, p := normPath(child), normPath(parent)
	if len(c) <= len(p) || !strings.EqualFold(c[:len(p)], p) {
		return false
	}
	return p == "/" || c[len(p)] == '/'
}

func samePath(a, b string) bool {
	return strings.EqualFold(normPath(a), normPath(b))
}

func normPath(s string) string {
	s = path.Clean(strings.ReplaceAll(s, `\`, "/"))
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s
}

func (m sixMatcher) is(dir string) bool {
	if !m.on || dir == "" {
		return false
	}
	r := resolvedPath(dir)
	for _, d := range m.dirs {
		if samePath(r, d) {
			return true
		}
	}
	n := normPath(r)
	i := strings.LastIndexByte(n, '/')
	if i < 0 || !sixNameRE.MatchString(n[i+1:]) {
		return false
	}
	for _, root := range m.roots {
		if samePath(n[:i], root) {
			return true
		}
	}
	return false
}

func (m sixMatcher) within(dir string) bool {
	if !m.on || dir == "" {
		return false
	}
	if m.sameDirAbove(dir) {
		return true
	}
	for d := resolvedPath(dir); d != ""; {
		if m.is(d) {
			return true
		}
		up := filepath.Dir(d)
		if up == d {
			return false
		}
		d = up
	}
	return false
}

func (m sixMatcher) sameDirAbove(dir string) bool {
	if len(m.ids) == 0 {
		return false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for d := abs; ; {
		if fi, err := os.Stat(d); err == nil {
			for _, id := range m.ids {
				if os.SameFile(fi, id) {
					return true
				}
			}
		}
		up := filepath.Dir(d)
		if up == d {
			return false
		}
		d = up
	}
}

func (m sixMatcher) holds(dir string) bool {
	if !m.on || dir == "" {
		return false
	}
	r := resolvedPath(dir)
	for _, d := range m.live {
		if samePath(d, r) || under(d, r) {
			return true
		}
	}
	return false
}

func (m sixMatcher) unsafeToPrepare(dir string) bool {
	def := filepath.Join(dir, "Default")
	return m.within(dir) || m.within(def) || m.holds(def)
}

func localOwner(dir string, hits []procHit) int {
	pid, local := lockOwner(dir)
	if pid <= 0 || local {
		return pid
	}
	for _, h := range hits {
		if h.pid == pid && SameDir(h.dir, dir) {
			return pid
		}
	}
	return 0
}

func (m sixMatcher) owners(hits []procHit) map[int]string {
	out := map[int]string{}
	if !m.on || len(hits) == 0 {
		return out
	}
	for _, d := range m.live {
		if pid := localOwner(d, hits); pid > 0 {
			out[pid] = d
		}
	}
	return out
}

func SameDir(a, b string) bool {
	return a != "" && b != "" && samePath(resolvedPath(a), resolvedPath(b))
}

func SixName(six Six) string {
	name := "Chrome · SLICC six profile"
	if six.Port != 0 && six.Port != sixInfo.DefaultPort {
		name += " " + strconv.Itoa(six.Port)
	}
	return name
}

func SixProfileEntry(six Six, in *Installed) Entry {
	e := Entry{ID: six.Label, Kind: KindSix, Tier: TierSix, Name: SixName(six), Installed: in, Six: &six}
	if in != nil {
		e.Version = in.Version
	}
	return e
}

func IsSixDir(o Options, dir string) bool {
	o = o.withDefaults()
	return newSixMatcher(o.platform(runtime.GOOS), true).is(dir)
}

func SixEntry(ep Endpoint) Entry {
	ep.Six = true
	return Entry{ID: EndpointID(ep), Kind: KindEndpoint, Tier: TierSix, Name: ep.Name, Version: ep.Version, Endpoint: &ep}
}

func ProbeSix(ctx context.Context, o Options, dir string) (*Endpoint, error) {
	if !isDir(dir) {
		return nil, ErrSixMissing
	}
	if !lockHeld(dir) {
		return nil, nil
	}
	d := discoveryFor(o)
	o = o.withDefaults()
	hits := processHits(ctx, o, d)
	owner := localOwner(dir, hits)
	if owner <= 0 {
		return nil, ErrSixBusy
	}
	client := o.httpClient()
	for _, c := range sixCandidates(hits, dir, owner) {
		ep, err := probeCandidate(ctx, client, c, o)
		if err != nil || ep.WSOnly || browserPID(ctx, o, ep.WebSocketURL) != owner {
			continue
		}
		ep.CDP = normalizedCDP(ep.CDP)
		return ep, nil
	}
	return nil, ErrSixBusy
}

func browserPID(ctx context.Context, o Options, wsURL string) int {
	ctx, cancel := context.WithTimeout(ctx, max(o.Timeout, 2*time.Second))
	defer cancel()
	c, err := cdp.Dial(ctx, wsURL)
	if err != nil {
		return 0
	}
	defer func() { _ = c.Close() }()
	var info struct {
		ProcessInfo []struct {
			Type string `json:"type"`
			ID   int    `json:"id"`
		} `json:"processInfo"`
	}
	if c.Call(ctx, "", "SystemInfo.getProcessInfo", nil, &info) != nil {
		return 0
	}
	for _, p := range info.ProcessInfo {
		if p.Type == "browser" {
			return p.ID
		}
	}
	return 0
}

func sixCandidates(hits []procHit, dir string, owner int) []candidate {
	var out []candidate
	seen := map[string]bool{}
	add := func(c candidate) {
		key := endpointKey(c.base) + c.wsPath
		if seen[key] {
			return
		}
		seen[key] = true
		c.dir, c.six = dir, true
		out = append(out, c)
	}
	if port, ws, err := ReadActivePort(dir); err == nil {
		add(candidate{base: "http://127.0.0.1:" + strconv.Itoa(port), wsPath: ws, source: SourceActivePort})
	}
	for _, h := range hits {
		if h.port > 0 && (h.pid == owner || SameDir(h.dir, dir)) {
			add(candidate{base: "http://127.0.0.1:" + strconv.Itoa(h.port), source: SourceProcess})
		}
	}
	return out
}

var sixVersionRE = regexp.MustCompile(`^\d+(\.\d+){3}`)

func sixLastVersion(dir string) string {
	if b, err := readSmall(filepath.Join(dir, "Last Version"), 1<<10); err == nil {
		if v := sixVersionRE.FindString(strings.TrimSpace(string(b))); v != "" {
			return v
		}
	}
	b, err := readSmall(filepath.Join(dir, "Local State"), 32<<20)
	if err != nil {
		return ""
	}
	var ls struct {
		Metrics struct {
			Stability struct {
				StatsVersion string `json:"stats_version"`
			} `json:"stability"`
		} `json:"user_experience_metrics"`
	}
	if json.NewDecoder(bytes.NewReader(b)).Decode(&ls) != nil {
		return ""
	}
	return sixVersionRE.FindString(ls.Metrics.Stability.StatsVersion)
}

func readSmall(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, limit))
}

func SixBrowser(dir string, installed []Installed) (Installed, bool) {
	var ins []Installed
	for _, in := range installed {
		if k, ok := knownByID(in.ID); ok && k.chromium && in.Engine == EngineChromium {
			ins = append(ins, in)
		}
	}
	sortInstalled(ins)
	if v := sixLastVersion(dir); v != "" {
		for _, in := range ins {
			if in.Version == v {
				return in, true
			}
		}
	}
	for _, in := range ins {
		if in.ID == catalog.Rank.ChromeID {
			return in, true
		}
	}
	return Installed{}, false
}

func LaunchSix(ctx context.Context, in Installed, six Six, lo LaunchOptions) (*Browser, error) {
	if lo.LaunchTimeout <= 0 {
		lo.LaunchTimeout = DefaultLaunchTimeout
	}
	if in.Engine != EngineChromium {
		return nil, fmt.Errorf("%s can't open SLICC six's Chrome profile", in.Name)
	}
	dir := six.Dir
	if !isDir(dir) {
		return nil, ErrSixMissing
	}
	if lockHeld(dir) {
		return nil, ErrSixBusy
	}
	staleAt, _ := os.Stat(filepath.Join(dir, ActivePortFile))
	stale, _ := os.ReadFile(filepath.Join(dir, ActivePortFile))
	name, args, mark, err := spawnMarked(in, SixChromiumArgs(dir, lo.URL, lo.Headless, !lo.NoSevenFlags, lo.ExtraArgs), dir, lo.Headless)
	if err != nil {
		return nil, err
	}
	b, err := start(in, name, args)
	if err != nil {
		return nil, err
	}
	b.mark = mark
	b.ProfileDir = dir
	b.Profile = six.Label
	b.six = true
	b.processes = lo.Processes
	b.stale, b.staleAt = stale, staleAt
	ctx, cancel := context.WithTimeout(ctx, lo.LaunchTimeout)
	defer cancel()
	if err := b.waitActivePort(ctx, lo); err != nil {
		return nil, b.abortWith(err)
	}
	b.claim(profileOwner(dir))
	return b, nil
}

func SixExists(dir string) error {
	if !isDir(dir) {
		return ErrSixMissing
	}
	return nil
}

func SixHeld(dir string) bool {
	return lockHeld(dir)
}

type osSixFS struct{}

func (osSixFS) Stat(name string) (fs.FileInfo, error) { return os.Stat(name) }

func (osSixFS) EvalSymlinks(name string) (string, error) { return filepath.EvalSymlinks(name) }

func FindSixHome(o Options) SixData {
	if !discoveryFor(o).profiles {
		return SixData{}
	}
	o = o.withDefaults()
	p := o.platform(runtime.GOOS)
	six := SixProfileFor(o, 0)
	roots, legacy := []string{o.profilesDir(p)}, []string{p.legacyProfilesDir()}
	if p.goos == "linux" {
		for _, k := range knownBrowsers {
			if k.linux.snap != "" {
				roots = append(roots, p.snapProfilesDir(k.linux.snap))
				legacy = append(legacy, p.snapLegacyProfilesDir(k.linux.snap))
			}
		}
	}
	look := SixLook{Six: six, Dir: absPath(six.Dir), SixRoot: absPath(p.sixRoot())}
	for _, r := range uniqueStrings(roots) {
		look.Roots = append(look.Roots, absPath(r))
	}
	for _, r := range uniqueStrings(legacy) {
		look.Legacy = append(look.Legacy, absPath(r))
	}
	return SixDataWith(osSixFS{}, look)
}

func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

func SixLocalIn(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, SixLocalData))
	return err == nil
}

func SameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(fa, fb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
