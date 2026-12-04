package integration

import "fmt"

func (f *fakeCDPBrowser) observePrivateIframe(frame func(string, string) (string, string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.privateIframe = frame
}

func iframeSampleOrContext(method, id, url, origin string) (string, []string) {
	if method == "Page.getFrameTree" {
		return fmt.Sprintf(`{"frameTree":{"frame":{"id":%q,"loaderId":%q,"url":%q,"securityOrigin":%q}}}`, id, "loader-"+id, url, origin), nil
	}
	return "{}", []string{fmt.Sprintf(`{"sessionId":"$SESSION","method":"Runtime.executionContextCreated","params":{"context":{"id":71,"uniqueId":"UC-71","origin":%q,"auxData":{"isDefault":true,"frameId":%q}}}}`, origin, id)}
}
func (f *fakeCDPBrowser) ordinaryIframeEvidence(origin string) {
	f.observePrivateIframe(func(id, _ string) (string, string) {
		switch id {
		case "F-in-seven":
			return origin + "/inner-seven", origin
		case "F-in-vault":
			return origin + "/inner-vault", origin
		}
		return "", ""
	})
}
