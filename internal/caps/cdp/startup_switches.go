package cdp

import "github.com/ai-ecoverse/slicc-cli/internal/protect"

func startupScriptsEnabled() bool {
	return true
}

func startupBindingsEnabled() bool {
	return false
}

func startupWithholdEnabled() bool {
	return true
}

func startupWrapEnabled() bool {
	return true
}

func startupVerifyEnabled() bool {
	return true
}

func startupGateOrigins(o *protect.Origins) []string {
	return o.Extra()
}

func startupSharedDocument(url string) bool {
	host := protect.Host(url)
	return host != "" && protect.StartupSharedSite(host)
}
