package cdp

const refusedCookieContext = "a cookie command may name only a live browser context this connection created, on the root connection or a browser session it attached"

var cookieContextMethods = commandSet(
	"Storage.getCookies", "Storage.setCookies", "Storage.clearCookies",
	"Network.getCookies", "Network.getAllCookies", "Network.setCookie", "Network.setCookies",
	"Network.deleteCookies", "Network.clearBrowserCookies", "Page.getCookies", "Page.deleteCookie",
)

var cookieDefaultMethods = commandSet(
	"Storage.getCookies", "Storage.setCookies", "Network.getCookies", "Network.getAllCookies", "Network.setCookie", "Network.setCookies",
)

func (g *guard) cookieContextRuleLocked(c *command) string {
	if !cookieContextMethods[c.method] {
		return ""
	}
	raw, named := c.params["browserContextId"]
	if !named {
		return ""
	}
	id, _ := raw.(string)
	if !g.browserRouteLocked(c) {
		return refusedCookieContext
	}
	if id != "" && cookieDefaultMethods[c.method] && g.contexts.defaults[id] {
		return ""
	}
	if !g.liveContextLocked(id) {
		return refusedCookieContext
	}
	return ""
}
