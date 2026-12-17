package integration

const opaqueSrcdocRows = 8

func opaqueSrcdocMutations() []unclassifiedMutation {
	m := func(name, file, anchor, replacement string, rows ...string) unclassifiedMutation {
		return unclassifiedMutation{name: name, edits: []unclassifiedEdit{{"internal/caps/cdp/" + file, anchor, replacement}}, named: rows}
	}
	return []unclassifiedMutation{
		m("AnyRootDocument", "childdoc.go", `docURL == "about:srcdoc"`, `docURL != ""`, "Child/sandboxed/protected-document", "Child/sandboxed/blank-root"),
		m("OpaqueFromAnyOrigin", "iframeoriginprobe.go", `p.opaque = f.origin != "" && opaqueConsoleOrigin(f.origin) && opaqueConsoleOrigin(p.contextOrigin)`, "p.opaque = true", "Child/ordinary-origin"),
	}
}
