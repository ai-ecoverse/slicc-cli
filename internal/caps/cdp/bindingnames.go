package cdp

import (
	_ "embed"
	"strings"
)

//go:embed binding-reserved.txt
var bindingReserved string

var reservedBindingNames = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range strings.Fields(bindingReserved) {
		names[name] = true
	}
	return names
}()

func allowedBindingName(name string) bool {
	return name != "" && len(name) <= maxBindingText && !reservedBindingNames[name]
}
