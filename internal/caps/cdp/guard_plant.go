package cdp

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const refusedPlant = "this origin holds sign-in credentials"

func plantHeaderTextOK(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c < 0x20 && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}

func plantHeaderNameOK(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}

func plantResponseCodeOK(c *command) bool {
	raw, has := c.params["responseCode"]
	if !has {
		return true
	}
	switch v := raw.(type) {
	case json.Number:
		_, err := v.Int64()
		return err == nil
	case float64:
		return v == float64(int64(v))
	case int, int32, int64:
		return true
	default:
		return false
	}
}

func plantResponsePhraseRule(c *command) string {
	raw, has := c.params["responsePhrase"]
	if !has {
		return ""
	}
	s, ok := raw.(string)
	if !ok || !plantHeaderTextOK(s) {
		return refusedPlant
	}
	if strings.Contains(s, ":") && cookieLineAmbiguous(s) {
		return refusedPlant
	}
	return ""
}

func plantHTTPStatusLine(s string) bool {
	if !strings.HasPrefix(s, "HTTP/") {
		return false
	}
	rest := s[len("HTTP/"):]
	i := 0
	if i >= len(rest) || rest[i] < '0' || rest[i] > '9' {
		return false
	}
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i >= len(rest) || rest[i] != '.' {
		return false
	}
	i++
	if i >= len(rest) || rest[i] < '0' || rest[i] > '9' {
		return false
	}
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i >= len(rest) || rest[i] != ' ' {
		return false
	}
	i++
	if i+3 > len(rest) {
		return false
	}
	for j := range 3 {
		if rest[i+j] < '0' || rest[i+j] > '9' {
			return false
		}
	}
	i += 3
	if i == len(rest) {
		return true
	}
	return rest[i] == ' '
}

func plantBinaryCookies(raw any) (lines []string, ok bool) {
	s, isStr := raw.(string)
	if !isStr {
		return nil, false
	}
	decoded, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, false
	}
	first := true
	for _, part := range strings.Split(string(decoded), "\x00") {
		if part == "" {
			continue
		}
		if part[0] == ' ' || part[0] == '\t' {
			return nil, false
		}
		if !plantHeaderTextOK(part) {
			return nil, false
		}
		if first {
			first = false
			if plantHTTPStatusLine(part) {
				continue
			}
			if !strings.Contains(part, ":") {
				return nil, false
			}
		} else if !strings.Contains(part, ":") {
			return nil, false
		}
		name, val, found := strings.Cut(part, ":")
		if !found {
			return nil, false
		}
		n := strings.TrimSpace(name)
		if strings.EqualFold(n, "set-cookie") || strings.EqualFold(n, "set-cookie2") {
			lines = append(lines, strings.TrimSpace(val))
		}
	}
	return lines, true
}

func plantResponseCookies(c *command) (lines []string, ok bool) {
	if raw, has := c.params["binaryResponseHeaders"]; has {
		bin, binOK := plantBinaryCookies(raw)
		if !binOK {
			return nil, false
		}
		lines = append(lines, bin...)
	}
	raw, has := c.params["responseHeaders"]
	if !has {
		return lines, true
	}
	list, isArr := raw.([]any)
	if !isArr {
		return nil, false
	}
	for _, h := range list {
		header, isMap := h.(map[string]any)
		if !isMap {
			return nil, false
		}
		name, nameOK := header["name"].(string)
		val, valOK := header["value"].(string)
		if !nameOK || !valOK || !plantHeaderNameOK(name) || !plantHeaderTextOK(val) {
			return nil, false
		}
		if strings.EqualFold(name, "Set-Cookie") || strings.EqualFold(name, "Set-Cookie2") {
			lines = append(lines, val)
		}
	}
	return lines, true
}

func (g *guard) plantCookieRuleLocked(c *command, id string) string {
	if c.method != "Fetch.fulfillRequest" && c.method != "Fetch.continueResponse" {
		return ""
	}
	if !plantResponseCodeOK(c) {
		return refusedPlant
	}
	if reason := plantResponsePhraseRule(c); reason != "" {
		return reason
	}
	lines, ok := plantResponseCookies(c)
	if !ok {
		return refusedPlant
	}
	if len(lines) == 0 {
		return ""
	}
	url, known := g.pauseURLs[requestKey{c.session, id}]
	if !known || url == "" {
		return refusedPlant
	}
	for _, line := range lines {
		if cookieLineAmbiguous(line) {
			return refusedPlant
		}
	}
	host := protect.Host(url)
	for _, line := range lines {
		domains, _ := cookieLineDomains(line)
		switch {
		case len(domains) == 0 && host == "":
			return refusedPlant
		case len(domains) == 0 && g.o.CookieDomain(host), slices.ContainsFunc(domains, g.o.CookieDomain):
			return refusedCookies
		}
	}
	return ""
}
