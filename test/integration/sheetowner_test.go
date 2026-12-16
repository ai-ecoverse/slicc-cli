package integration

const sheetOwnerRows = 15

func sheetOwnerMutations() []unclassifiedMutation {
	edit := func(file, anchor, replacement string) []unclassifiedEdit {
		return []unclassifiedEdit{{"internal/" + file, anchor, replacement}}
	}
	ordinary := []string{"Ordinary/seven", "Ordinary/vault", "Ordinary/blob", "Ordinary/redirect", "Ordinary/hop"}
	return []unclassifiedMutation{
		{name: "WithholdProtectedOriginSheets", edits: edit("caps/cdp/assets.go", "\tif shown {\n\t\tasset, redirected = false, false\n\t}\n", ""), named: ordinary},
		{name: "RedactShownSheetURL", edits: edit("caps/cdp/scrub.go", "sheet, sheetURL := g.keepShownSheetURL(m)", "sheet, sheetURL := map[string]any(nil), \"\""), named: []string{"Ordinary/seven", "Ordinary/vault", "Ordinary/blob", "Ordinary/redirect"}},
		{name: "ShowProtectedSchemeSheets", edits: edit("protect/memo.go", "return c.Protected && (c.Role == engine.Seven || c.Role == engine.Slicc || c.Role == engine.Extra), err", "return c.Protected, err"), named: []string{"URL/extension", "URL/file", "URL/browser", "URL/extension-redirect"}},
		{name: "IgnoreSheetRedirectScheme", edits: edit("caps/cdp/assets.go", "!g.o.SheetOrigin(c)", "false"), named: []string{"URL/extension-redirect"}},
		{name: "TrustAnySheetFrame", edits: edit("caps/cdp/assets.go", "return g.frames[t.id][frame] && known &&", "return true || g.frames[t.id][frame] && known &&"), named: []string{"URL/unknown-frame", "URL/no-frame"}},
	}
}
