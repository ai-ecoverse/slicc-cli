package integration

const sheetOwnerRows = 20

func sheetOwnerMutations() []unclassifiedMutation {
	edit := func(file, anchor, replacement string) []unclassifiedEdit {
		return []unclassifiedEdit{{"internal/" + file, anchor, replacement}}
	}
	o := func(rows ...string) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = "Ordinary/" + r
		}
		return out
	}
	return []unclassifiedMutation{
		{name: "WithholdProtectedOriginSheets", edits: edit("caps/cdp/assets.go", "\tif shown {\n\t\tasset, redirected = false, false\n\t}\n", ""), named: o("seven", "vault", "blob", "redirect", "hop"), incidental: []string{"Full", "Opaque/Runtime.evaluate", "Opaque/Runtime.callFunctionOn"}},
		{name: "KeepSheetURLs", edits: edit("caps/cdp/scrub.go", "sheets := g.cutSheetURLs(m)", "sheets := false"), named: o("seven", "vault", "redirect", "hop", "source-map"), incidental: []string{"Full"}},
		{name: "KeepOrdinarySheetURLs", edits: edit("caps/cdp/assets.go", "!all && !g.o.URL(u) && !g.o.Loaded(u)", "!g.o.URL(u) && !g.o.Loaded(u)"), named: o("seven", "redirect", "hop", "source-map"), incidental: []string{"Full"}},
		{name: "KeepSourceMapOrigin", edits: edit("caps/cdp/assets.go", "\t\tif k == \"sourceMapURL\" {\n\t\t\tcut = \"\"\n\t\t}\n", ""), named: o("seven", "vault", "redirect", "hop", "source-map"), incidental: []string{"Full"}},
		{name: "IgnoreSourceMapURL", edits: edit("caps/cdp/assets.go", "shown || asset || g.sheetURLProtected(raw.Header)", "shown || asset"), named: o("source-map")},
		{name: "CutOnlySheetObjects", edits: edit("caps/cdp/assets.go", "stack = append(stack, sheetNode{v, id, n.depth + 1})", "stack = append(stack, sheetNode{v, \"\", n.depth + 1})"), named: o("redirect", "hop", "source-map")},
		{name: "DescendOpaqueValues", edits: edit("caps/cdp/assets.go", "\t\t\t\tif !opaque[k] {\n\t\t\t\t\tstack = append(stack, sheetNode{v, id, n.depth + 1})\n\t\t\t\t}", "\t\t\t\t_ = k\n\t\t\t\tstack = append(stack, sheetNode{v, id, n.depth + 1})"), named: []string{"Opaque/Runtime.evaluate", "Opaque/Runtime.callFunctionOn"}},
		{name: "ForgetCutSheetsWhenFull", edits: edit("caps/cdp/assets.go", "changed = g.cutSheetFields(t, sheets.has(id)) || changed", "changed = g.cutSheetFields(t, sheets.surely(id)) || changed"), named: []string{"Full"}},
		{name: "ShowProtectedSchemeSheets", edits: edit("protect/memo.go", "return c.Protected && (c.Role == engine.Seven || c.Role == engine.Slicc || c.Role == engine.Extra), err", "return c.Protected, err"), named: []string{"URL/extension", "URL/file", "URL/browser", "URL/extension-redirect"}},
		{name: "IgnoreSheetRedirectScheme", edits: edit("caps/cdp/assets.go", "!g.o.SheetOrigin(c)", "false"), named: []string{"URL/extension-redirect"}},
		{name: "TrustAnySheetFrame", edits: edit("caps/cdp/assets.go", "return g.frames[t.id][frame] && known &&", "return true || g.frames[t.id][frame] && known &&"), named: []string{"URL/unknown-frame", "URL/no-frame"}},
	}
}
