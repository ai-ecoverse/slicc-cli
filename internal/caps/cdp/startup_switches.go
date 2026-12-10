package cdp

import "github.com/ai-ecoverse/slicc-cli/internal/protect"

func startupScriptsEnabled() bool {
	return true
}

func startupBindingsEnabled() bool {
	return false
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
