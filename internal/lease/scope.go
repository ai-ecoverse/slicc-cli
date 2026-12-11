package lease

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	strictjson "github.com/go-jose/go-jose/v4/json"
)

const (
	CanRead     = "read"
	CanInteract = "interact"
	CanEval     = "eval"
	CanCookies  = "cookies"
	CanStorage  = "storage"
)

var Capabilities = []string{CanRead, CanInteract, CanEval, CanCookies, CanStorage}

var CapabilityText = map[string]string{
	CanRead:     "navigate, go back and forward, reload, read page text and element refs",
	CanInteract: "click, hover, type, fill, press keys, select, check and scroll",
	CanEval:     "run JavaScript in the page with the signed-in account's privileges",
	CanCookies:  "read the page's cookies, including HttpOnly session cookies",
	CanStorage:  "read localStorage and sessionStorage",
}

var opCan = map[string]string{
	"goto": CanRead, "snapshot": CanRead, "back": CanRead, "forward": CanRead, "reload": CanRead,
	"click": CanInteract, "dblclick": CanInteract, "hover": CanInteract, "fill": CanInteract, "type": CanInteract,
	"press": CanInteract, "select": CanInteract, "check": CanInteract, "uncheck": CanInteract, "scroll": CanInteract,
	"eval":    CanEval,
	"cookies": CanCookies,
	"storage": CanStorage,
}

func OpCapability(op string) string { return opCan[op] }

func effective(can []string) []string {
	if can == nil {
		return []string{CanRead}
	}
	return can
}

func ValidCan(can []string) bool {
	if can == nil {
		return true
	}
	if len(can) == 0 || can[0] != CanRead {
		return false
	}
	last := -1
	for _, c := range can {
		i := slices.Index(Capabilities, c)
		if i <= last {
			return false
		}
		last = i
	}
	return true
}

func CanonicalCan(can []string) []string {
	out := []string{CanRead}
	for _, c := range Capabilities[1:] {
		if slices.Contains(can, c) {
			out = append(out, c)
		}
	}
	return out
}

func subset[T comparable](small, big []T) bool {
	for _, v := range small {
		if !slices.Contains(big, v) {
			return false
		}
	}
	return true
}

type Scope struct {
	Allow []Rule   `json:"allow"`
	Can   []string `json:"can"`
	Exp   int64    `json:"exp"`
}

type Ask struct {
	ID    string   `json:"ask"`
	Allow []Rule   `json:"allow,omitempty"`
	Can   []string `json:"can,omitempty"`
	At    int64    `json:"at"`
}

type Record struct {
	At      time.Time `json:"at"`
	Lease   string    `json:"lease"`
	Op      string    `json:"op"`
	Detail  string    `json:"detail,omitempty"`
	Outcome string    `json:"outcome"`
	Size    int       `json:"size,omitempty"`
}

type call struct {
	URL        string `json:"url,omitempty"`
	Ref        string `json:"ref,omitempty"`
	Text       string `json:"text,omitempty"`
	Key        string `json:"key,omitempty"`
	Value      string `json:"value,omitempty"`
	Expression string `json:"expression,omitempty"`
	Name       string `json:"name,omitempty"`
	Area       string `json:"area,omitempty"`
	DX         int    `json:"dx,omitempty"`
	DY         int    `json:"dy,omitempty"`
}

var callFields = map[string][]string{
	"goto": {"url"}, "snapshot": {}, "back": {}, "forward": {}, "reload": {},
	"click": {"ref"}, "dblclick": {"ref"}, "hover": {"ref"}, "check": {"ref"}, "uncheck": {"ref"},
	"fill": {"ref", "text"}, "type": {"text"}, "press": {"key"}, "select": {"ref", "value"},
	"scroll": {"dx", "dy"}, "eval": {"expression"}, "cookies": {"name"}, "storage": {"area", "key"},
}

var requiredFields = map[string][]string{
	"goto": {"url"}, "click": {"ref"}, "dblclick": {"ref"}, "hover": {"ref"}, "check": {"ref"}, "uncheck": {"ref"},
	"fill": {"ref"}, "type": {"text"}, "press": {"key"}, "select": {"ref", "value"}, "eval": {"expression"}, "storage": {"area"},
}

func parseCall(op string, raw json.RawMessage) (call, bool) {
	var c call
	allowed, known := callFields[op]
	if !known {
		return c, false
	}
	var fields map[string]json.RawMessage
	var probe any
	if len(raw) == 0 || !utf8.Valid(raw) || strictjson.Unmarshal(raw, &probe) != nil || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return c, false
	}
	for k := range fields {
		if !slices.Contains(allowed, k) {
			return c, false
		}
	}
	for _, k := range requiredFields[op] {
		if _, ok := fields[k]; !ok {
			return c, false
		}
	}
	if json.Unmarshal(raw, &c) != nil {
		return c, false
	}
	return c, c.valid(op)
}

func (c call) valid(op string) bool {
	if !utf8.ValidString(c.Text) || len(c.Text) > 4096 || len(c.Expression) > 6144 || len(c.Ref) > 16 || len(c.Key) > 32 || len(c.Value) > 1024 || len(c.Name) > 256 || len(c.URL) > 2048 {
		return false
	}
	if c.Ref != "" && !validRef(c.Ref) || c.Area != "" && c.Area != "local" && c.Area != "session" || c.DX < -10000 || c.DX > 10000 || c.DY < -10000 || c.DY > 10000 {
		return false
	}
	return op != "press" || keyOf(c.Key) != nil
}

func validRef(s string) bool {
	if len(s) < 2 || s[0] != 'e' {
		return false
	}
	n, e := strconv.Atoi(s[1:])
	return e == nil && n > 0 && n < 1<<20 && strconv.Itoa(n) == s[1:]
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func (c call) detail(op string) string {
	switch op {
	case "goto":
		return c.URL
	case "click", "dblclick", "hover", "check", "uncheck":
		return c.Ref
	case "fill":
		return c.Ref + " " + strconv.Quote(clip(c.Text, 40))
	case "type":
		return strconv.Quote(clip(c.Text, 48))
	case "press":
		return c.Key
	case "select":
		return c.Ref + " " + strconv.Quote(clip(c.Value, 40))
	case "scroll":
		return strconv.Itoa(c.DX) + "," + strconv.Itoa(c.DY)
	case "eval":
		return clip(c.Expression, 60)
	case "cookies":
		return c.Name
	case "storage":
		if c.Key != "" {
			return c.Area + " " + clip(c.Key, 40)
		}
		return c.Area
	}
	return ""
}
