package integration

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	plRawTimer  = regexp.MustCompile(`\btime\.AfterFunc\(`)
	plPageWrite = regexp.MustCompile(`\brl\.s\.(Write|TryWrite)\(`)
)

var plVerdictFields = map[string]map[string]bool{
	"target":      {"protected": true, "gone": true, "url": true, "typ": true, "document": true, "documentRevision": true, "originProbe": true, "originUnreadable": true, "originWitness": true, "popupVerdict": true, "workerWitness": true, "workerNeedsWitness": true, "parentFrame": true, "framePage": true, "frameRemoved": true, "opener": true, "openerFrame": true, "sealCandidate": true, "sealedURL": true},
	"session":     {"target": true, "parent": true, "typ": true, "refused": true, "waiting": true},
	"heldSession": {"target": true, "parent": true, "typ": true, "waiting": true, "resumed": true},
	"navTarget":   {"done": true, "failed": true, "confirm": true, "session": true, "errorURL": true, "loaderID": true, "navGen": true, "revision": true, "target": true},
}

var plFrameMaps = map[string]bool{"ownFrames": true, "eventFrames": true, "frameParents": true, "blockedChildren": true, "childFrames": true}

var plVerdictMaps = map[string]bool{"sessions": true, "held": true, "frameAttaches": true, "frameCompletions": true, "hidden": true, "hiddenOwner": true, "refused": true, "unknown": true, "sealedTabs": true, "iframeReaders": true, "navSessions": true, "navTargets": true, "gone": true, "browserSessions": true, "targets": true, "attachCut": true, "docIdentityTaint": true, "docFailed": true, "docPassed": true, "frames": true}

type plSourceSite struct {
	at, what, want string
	ok             bool
}

func plTypedSources(t *testing.T, dir string) (*token.FileSet, []*ast.File, *types.Info) {
	t.Helper()
	fset := token.NewFileSet()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no sources in %s: %v", dir, err)
	}
	var files []*ast.File
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	if _, err := conf.Check("cdp", fset, files, info); err != nil {
		t.Fatal(err)
	}
	return fset, files, info
}

func plNamed(info *types.Info, e ast.Expr) string {
	tv, ok := info.Types[e]
	if !ok {
		return ""
	}
	typ := tv.Type
	if p, ok := typ.(*types.Pointer); ok {
		typ = p.Elem()
	}
	if n, ok := typ.(*types.Named); ok {
		return n.Obj().Name()
	}
	return ""
}

func plMarkCall(s ast.Stmt) string {
	es, ok := s.(*ast.ExprStmt)
	if !ok {
		return ""
	}
	ce, ok := es.X.(*ast.CallExpr)
	if !ok {
		return ""
	}
	switch f := ce.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

func plGuardMap(info *types.Info, e ast.Expr) string {
	if ix, ok := e.(*ast.IndexExpr); ok {
		e = ix.X
	}
	if se, ok := e.(*ast.SelectorExpr); ok && plNamed(info, se.X) == "guard" && (plVerdictMaps[se.Sel.Name] || plFrameMaps[se.Sel.Name] || plAdmitMaps[se.Sel.Name]) {
		return se.Sel.Name
	}
	return ""
}

var plAdmitMaps = map[string]bool{"docIdentityCalls": true}

func plWant(m, op string) string {
	if plAdmitMaps[m] {
		switch op {
		case "delete":
			return "dropPlacementAdmitLocked"
		case "clear":
			return "clearPlacementAdmitsLocked"
		}
		return "notePlacementAdmitLocked"
	}
	if plFrameMaps[m] {
		return "frameEdit"
	}
	return "invalidatePlacement"
}

func plClassify(info *types.Info, s ast.Stmt, navRecv bool) (string, string) {
	field := func(x *ast.SelectorExpr) (string, string) {
		owner := plNamed(info, x.X)
		if !plVerdictFields[owner][x.Sel.Name] {
			return "", ""
		}
		if owner == "navTarget" && navRecv {
			return owner + "." + x.Sel.Name, "placementNavMark"
		}
		return owner + "." + x.Sel.Name, "invalidatePlacement"
	}
	switch st := s.(type) {
	case *ast.AssignStmt:
		if st.Tok == token.DEFINE {
			return "", ""
		}
		if len(st.Rhs) == 1 {
			if cl, ok := st.Rhs[0].(*ast.CompositeLit); ok && len(cl.Elts) == 0 {
				if _, isMap := cl.Type.(*ast.MapType); isMap {
					return "", ""
				}
			}
		}
		for _, l := range st.Lhs {
			if x, ok := l.(*ast.SelectorExpr); ok {
				if what, want := field(x); what != "" {
					return what, want
				}
			}
			if m := plGuardMap(info, l); m != "" {
				return "g." + m, plWant(m, "set")
			}
		}
	case *ast.IncDecStmt:
		if x, ok := st.X.(*ast.SelectorExpr); ok {
			if what, want := field(x); what != "" {
				return what, want
			}
		}
		if m := plGuardMap(info, st.X); m != "" {
			return "g." + m + "++", plWant(m, "set")
		}
	case *ast.ExprStmt:
		if ce, ok := st.X.(*ast.CallExpr); ok {
			if id, ok := ce.Fun.(*ast.Ident); ok && (id.Name == "delete" || id.Name == "clear") && len(ce.Args) > 0 {
				if m := plGuardMap(info, ce.Args[0]); m != "" {
					return id.Name + " g." + m, plWant(m, id.Name)
				}
			}
		}
	}
	return "", ""
}

func plSites(fset *token.FileSet, files []*ast.File, info *types.Info) []plSourceSite {
	var sites []plSourceSite
	for _, f := range files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			navRecv := fd.Recv != nil && len(fd.Recv.List) == 1 && plNamed(info, fd.Recv.List[0].Type) == "navTarget"
			var walk func(list []ast.Stmt)
			walk = func(list []ast.Stmt) {
				for i, s := range list {
					marked := func(want string) bool {
						for j := i + 1; j < len(list) && j <= i+3; j++ {
							got := plMarkCall(list[j])
							if got == want {
								return true
							}
							if got != "invalidatePlacement" && got != "frameEdit" && got != "placementNavMark" && got != "ownNav" && got != "dropPlacementAdmitLocked" && got != "clearPlacementAdmitsLocked" && got != "notePlacementAdmitLocked" {
								return false
							}
						}
						return false
					}
					if what, want := plClassify(info, s, navRecv); what != "" {
						p := fset.Position(s.Pos())
						sites = append(sites, plSourceSite{filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line), what, want, marked(want)})
					}
					if cl, ok := s.(*ast.AssignStmt); ok && len(cl.Rhs) == 1 {
						if u, ok := cl.Rhs[0].(*ast.UnaryExpr); ok {
							if lit, ok := u.X.(*ast.CompositeLit); ok {
								if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "navTarget" {
									p := fset.Position(s.Pos())
									sites = append(sites, plSourceSite{filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line), "new navTarget", "ownNav", marked("ownNav")})
								}
							}
						}
					}
					ast.Inspect(s, func(n ast.Node) bool {
						switch b := n.(type) {
						case *ast.BlockStmt:
							if n != ast.Node(s) {
								walk(b.List)
								return false
							}
						case *ast.CaseClause:
							walk(b.Body)
							return false
						case *ast.CommClause:
							walk(b.Body)
							return false
						}
						return true
					})
				}
			}
			walk(fd.Body.List)
		}
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].at < sites[j].at })
	return sites
}

func TestCDPPlacementSources(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "caps", "cdp")
	fset, files, info := plTypedSources(t, dir)
	sites := plSites(fset, files, info)
	kinds := map[string]int{}
	for _, s := range sites {
		kinds[s.want]++
		if !s.ok {
			t.Errorf("%s: %s without %s right after it", s.at, s.what, s.want)
		}
	}
	checked := map[string]int{}
	carryCalls, carryAppends, admitGate := 0, 0, 0
	for _, file := range files {
		name := fset.Position(file.Pos()).Filename
		base := filepath.Base(name)
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		for i, line := range strings.Split(src, "\n") {
			at := base + ":" + strconv.Itoa(i+1)
			if plRawTimer.MatchString(line) {
				checked["timer-helper"]++
				if base != "placement.go" {
					t.Errorf("%s: a timer outside the placement helper: %s", at, strings.TrimSpace(line))
				}
			}
			if strings.Contains(line, "g.afterFunc(") {
				checked["wrapped-timer"]++
			}
			if strings.Contains(line, "g.afterRequestHold(") {
				checked["request-hold-timer"]++
			}
			if plPageWrite.MatchString(line) {
				checked["page-write"]++
				if base != "placementwrite.go" && base != "debugger.go" {
					t.Errorf("%s: a page-bound write outside the stamped writer: %s", at, strings.TrimSpace(line))
				}
			}
			if strings.Contains(line, "g.carryDocumentStampLocked(") {
				carryCalls++
				if base != "documentidentity.go" {
					t.Errorf("%s: a held message carries its ingress stamp outside the document identity release", at)
				}
			}
			if strings.Contains(line, "g.placement.carried = append(g.placement.carried, ") {
				carryAppends++
			}
			if strings.Contains(line, "&ingressStamp{") && base != "placement.go" {
				t.Errorf("%s: an ingress stamp made outside placement.go", at)
			}
			if strings.Contains(line, "method != carriedMethod") {
				admitGate++
			}
			if strings.HasPrefix(base, "placement") && strings.Contains(line, "sync.Map") {
				t.Errorf("%s: a shared registry in the placement code", at)
			}
		}
		if base == "placement.go" {
			if !strings.Contains(src, `carriedMethod    = "DOM.getDocument"`) {
				t.Error("the carried method is not DOM.getDocument")
			}
			i := strings.Index(src, "func (g *guard) carryDocumentStampLocked(")
			j := strings.Index(src[i:], "\n}\n")
			if i < 0 || !strings.Contains(src[i:i+j], "if method != carriedMethod ||") {
				t.Error("the carried stamp is not gated on the held entry's method")
			}
		}
		if base == "documentidentity.go" {
			i := strings.Index(src, "func (g *guard) releaseDocIdentityHoldLocked(")
			j := strings.Index(src[i:], "\n}\n")
			body := src[i : i+j]
			if strings.Count(body, "g.carryDocumentStampLocked(k, h.method, h.data)") != 1 || !strings.Contains(body, "\tdefault:\n\t\tg.carryDocumentStampLocked(k, h.method, h.data)\n\t\tsend = append(send, g.deliverDocIdentityDataLocked(h)...)\n") {
				t.Error("the carried stamp is not limited to the positive identity release")
			}
		}
	}
	t.Logf("ci-receipt sources sites=%d marks=%v lines=%v carry-calls=%d", len(sites), kinds, checked, carryCalls)
	if carryCalls != 1 || carryAppends != 1 || admitGate != 2 || kinds["dropPlacementAdmitLocked"] < 3 || kinds["notePlacementAdmitLocked"] != 1 || kinds["clearPlacementAdmitsLocked"] != 1 {
		t.Fatalf("held stamp paths: calls=%d appends=%d gates=%d marks=%v", carryCalls, carryAppends, admitGate, kinds)
	}
	if checked["timer-helper"] != 1 || checked["wrapped-timer"]+checked["request-hold-timer"] < 30 || checked["request-hold-timer"] != len(plRequestHolds) || checked["page-write"] != 3 || len(sites) < 150 {
		t.Fatalf("source shape changed: %v sites=%d", checked, len(sites))
	}
}

var plRequestHolds = map[string]string{
	"expireExtrasLater":   "expireExtras",
	"expireAnswerLater":   "expireAnswer",
	"queueRecordedLocked": "expireRecorded",
}

var plAdvanceCalls = map[string]bool{"invalidatePlacement": true, "frameEdit": true, "placementNavMark": true, "ownNav": true, "afterFunc": true, "timerFunc": true, "notePlacementLocked": true, "currentPlacementLocked": true, "enablePlacement": true}

var plHoldBoundary = map[string]bool{"writePage": true, "afterRequestHold": true}

var plHoldValues = map[string]bool{"fn": true, "bad": true, "fallback": true, "logf": true, "tryReserveBytes": true, "flush": true}

func plFuncValue(info *types.Info, ce *ast.CallExpr) string {
	if tv, ok := info.Types[ce.Fun]; ok && tv.IsType() {
		return ""
	}
	var id *ast.Ident
	switch f := ce.Fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	case *ast.FuncLit:
		return ""
	default:
		return "?"
	}
	if _, builtin := info.Uses[id].(*types.Builtin); builtin {
		return ""
	}
	return id.Name
}

type plDecl struct {
	fd   *ast.FuncDecl
	base string
	from int
	to   int
}

func plCallee(info *types.Info, ce *ast.CallExpr) *types.Func {
	var id *ast.Ident
	switch f := ce.Fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	}
	if id == nil {
		return nil
	}
	fn, _ := info.Uses[id].(*types.Func)
	return fn
}

func plRequestHoldReach(fset *token.FileSet, files []*ast.File, info *types.Info) (holds map[string][]string, problems []string) {
	decls := map[*types.Func]plDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if fn, ok := info.Defs[fd.Name].(*types.Func); ok {
				decls[fn] = plDecl{fd, filepath.Base(fset.Position(fd.Pos()).Filename), fset.Position(fd.Pos()).Line, fset.Position(fd.End()).Line}
			}
		}
	}
	sites := map[string][]int{}
	for _, s := range plSites(fset, files, info) {
		base, line, _ := strings.Cut(s.at, ":")
		n, _ := strconv.Atoi(line)
		sites[base] = append(sites[base], n)
	}
	holds = map[string][]string{}
	for _, d := range decls {
		ast.Inspect(d.fd.Body, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn := plCallee(info, ce)
			if fn == nil || fn.Name() != "afterRequestHold" {
				return true
			}
			at := d.base + ":" + strconv.Itoa(fset.Position(ce.Pos()).Line)
			want, listed := plRequestHolds[d.fd.Name.Name]
			if !listed || len(ce.Args) != 2 {
				problems = append(problems, at+": a request-hold timer outside the listed holds")
				return true
			}
			lit, ok := ce.Args[1].(*ast.FuncLit)
			if !ok {
				problems = append(problems, at+": a request-hold timer without its callback in place")
				return true
			}
			seen := map[*types.Func]bool{}
			var reached []string
			var queue []ast.Node
			queue = append(queue, lit.Body)
			named := false
			for len(queue) > 0 {
				body := queue[0]
				queue = queue[1:]
				ast.Inspect(body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok && plCallee(info, call) == nil {
						if v := plFuncValue(info, call); v != "" && !plHoldValues[v] {
							problems = append(problems, fmt.Sprintf("%s: the %s hold calls the func value %s at %s", at, d.fd.Name.Name, v, fset.Position(call.Pos())))
						}
						return true
					}
					id, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					callee, ok := info.Uses[id].(*types.Func)
					if !ok {
						return true
					}
					if plAdvanceCalls[callee.Name()] {
						problems = append(problems, fmt.Sprintf("%s: the %s hold reaches %s at %s", at, d.fd.Name.Name, callee.Name(), fset.Position(id.Pos())))
					}
					if callee.Name() == want {
						named = true
					}
					next, declared := decls[callee]
					if !declared || seen[callee] || plHoldBoundary[callee.Name()] {
						return true
					}
					seen[callee] = true
					reached = append(reached, callee.Name())
					for _, line := range sites[next.base] {
						if line >= next.from && line <= next.to {
							problems = append(problems, fmt.Sprintf("%s: the %s hold reaches a placement fact in %s at %s:%d", at, d.fd.Name.Name, callee.Name(), next.base, line))
						}
					}
					queue = append(queue, next.fd.Body)
					return true
				})
			}
			if !named {
				problems = append(problems, at+": the "+d.fd.Name.Name+" hold does not call "+want)
			}
			sort.Strings(reached)
			holds[d.fd.Name.Name] = reached
			return true
		})
	}
	for name := range plRequestHolds {
		if _, ok := holds[name]; !ok {
			problems = append(problems, name+": no request-hold timer")
		}
	}
	return holds, problems
}

func TestCDPPlacementRequestHoldSources(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "caps", "cdp")
	fset, files, info := plTypedSources(t, dir)
	holds, problems := plRequestHoldReach(fset, files, info)
	for _, name := range []string{"expireExtrasLater", "expireAnswerLater", "queueRecordedLocked"} {
		t.Logf("ci-receipt request-hold %s reaches %d functions: %s", name, len(holds[name]), strings.Join(holds[name], " "))
	}
	for _, p := range problems {
		t.Error(p)
	}
	for name, reached := range holds {
		if len(reached) == 0 {
			t.Errorf("%s: the reach walk found no callee", name)
		}
	}
}
