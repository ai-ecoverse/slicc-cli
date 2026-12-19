package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"unsafe"

	"go.yaml.in/yaml/v4"
)

const (
	ntfyHostKey   = "default-host"
	ntfyTokenKey  = "default-token"
	ntfyMaxConfig = 1 << 20
	ntfyPrivate   = 0o600
)

//go:wasmimport slicc_fs fd_chmod
func sliccFdChmod(fd int32, mode int32) int32

//go:wasmimport slicc_fs fd_mode
func sliccFdMode(fd int32, out unsafe.Pointer) int32

var errNoModes = errors.New("this SLICC kernel can't set file modes, so slicc won't put a token there")

func fdChmod(f *os.File, mode uint32) error {
	switch e := syscall.Errno(uint32(sliccFdChmod(int32(f.Fd()), int32(mode)))); e {
	case 0:
		return nil
	case syscall.ENOSYS:
		return errNoModes
	default:
		return fmt.Errorf("can't make %s private: %w", f.Name(), e)
	}
}

func fdMode(f *os.File) (uint32, bool) {
	var mode uint32
	if sliccFdMode(int32(f.Fd()), unsafe.Pointer(&mode)) != 0 {
		return 0, false
	}
	return mode & 0o7777, true
}

type ntfyRefusal struct{ why string }

func (e *ntfyRefusal) Error() string { return e.why }

type ntfyEntry struct {
	key, value *yaml.Node
	next       int
}

type ntfyConfig struct {
	text    []byte
	root    *yaml.Node
	entries map[string]ntfyEntry
}

func parseNtfyConfig(text []byte) (*ntfyConfig, error) {
	c := &ntfyConfig{text: text, entries: map[string]ntfyEntry{}}
	dec := yaml.NewDecoder(bytes.NewReader(text))
	var doc yaml.Node
	switch err := dec.Decode(&doc); {
	case errors.Is(err, io.EOF):
		return c, nil
	case err != nil:
		return nil, &ntfyRefusal{fmt.Sprintf("it isn't valid YAML (%v)", err)}
	}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case err == nil:
		return nil, &ntfyRefusal{"it holds more than one YAML document"}
	case !errors.Is(err, io.EOF):
		return nil, &ntfyRefusal{fmt.Sprintf("it isn't valid YAML (%v)", err)}
	}
	var v any
	if err := doc.Decode(&v); err != nil {
		return nil, &ntfyRefusal{fmt.Sprintf("it isn't valid YAML (%v)", err)}
	}
	if len(doc.Content) != 1 {
		return c, nil
	}
	root := doc.Content[0]
	switch {
	case root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null":
		return c, nil
	case root.Kind != yaml.MappingNode:
		return nil, &ntfyRefusal{"its top level isn't a list of key: value settings"}
	case root.Style&yaml.FlowStyle != 0:
		return nil, &ntfyRefusal{"it is one {…} mapping, which slicc doesn't rewrite"}
	}
	c.root = root
	for i := 0; i+1 < len(root.Content); i += 2 {
		k := root.Content[i]
		if k.Kind == yaml.ScalarNode && (k.Value == ntfyHostKey || k.Value == ntfyTokenKey) {
			c.entries[k.Value] = ntfyEntry{key: k, value: root.Content[i+1], next: i + 2}
		}
	}
	return c, nil
}

func (c *ntfyConfig) value(key string) string {
	e, ok := c.entries[key]
	if ok && e.value.Kind == yaml.ScalarNode && e.value.ShortTag() == "!!str" {
		return e.value.Value
	}
	return ""
}

func (c *ntfyConfig) holds(key, want string) bool {
	return want != "" && c.value(key) == want
}

func splitLines(text []byte) []string {
	var lines []string
	for len(text) > 0 {
		n := bytes.IndexByte(text, '\n') + 1
		if n == 0 {
			n = len(text)
		}
		lines = append(lines, string(text[:n]))
		text = text[n:]
	}
	return lines
}

func ntfyFiller(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || t == "..." || strings.HasPrefix(t, "#")
}

type ntfyEdit struct {
	start, end int
	line       string
}

func (c *ntfyConfig) edits(lines []string, settings [][2]string, indent, eol string) ([]ntfyEdit, []string) {
	var edits []ntfyEdit
	var adds []string
	for _, s := range settings {
		line := indent + s[0] + ": " + s[1] + eol
		e, ok := c.entries[s[0]]
		switch {
		case !ok:
			adds = append(adds, line)
		case c.holds(s[0], s[1]):
		default:
			start, end := e.key.Line-1, len(lines)
			if e.next < len(c.root.Content) {
				end = c.root.Content[e.next].Line - 1
			}
			for end > start+1 && ntfyFiller(lines[end-1]) {
				end--
			}
			edits = append(edits, ntfyEdit{start, end, line})
		}
	}
	if len(edits) == 2 && edits[1].start < edits[0].start {
		edits[0], edits[1] = edits[1], edits[0]
	}
	return edits, adds
}

func (c *ntfyConfig) merged(host, token string) ([]byte, error) {
	lines := splitLines(c.text)
	eol, indent, at := "\n", "", len(lines)
	if len(lines) > 0 && strings.HasSuffix(lines[0], "\r\n") {
		eol = "\r\n"
	}
	if c.root != nil && len(c.root.Content) > 0 {
		first := c.root.Content[0]
		at, indent = first.Line-1, strings.Repeat(" ", first.Column-1)
	}
	edits, adds := c.edits(lines, [][2]string{{ntfyHostKey, host}, {ntfyTokenKey, token}}, indent, eol)
	if len(edits) == 0 && len(adds) == 0 {
		return c.text, nil
	}
	var b strings.Builder
	for i := 0; i < len(lines); {
		if i == at {
			b.WriteString(strings.Join(adds, ""))
			adds = nil
		}
		if len(edits) > 0 && edits[0].start == i {
			b.WriteString(edits[0].line)
			i, edits = edits[0].end, edits[1:]
			continue
		}
		b.WriteString(lines[i])
		i++
	}
	if len(adds) > 0 {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString(eol)
		}
		b.WriteString(strings.Join(adds, ""))
	}
	out := []byte(b.String())
	if !ntfySame(c.text, out, host, token) {
		return nil, &ntfyRefusal{"its default-host or default-token is written over several lines, or with an anchor or a merge key, so slicc can't change them without touching its other settings"}
	}
	return out, nil
}

func ntfySame(before, after []byte, host, token string) bool {
	c, err := parseNtfyConfig(after)
	if err != nil || !c.holds(ntfyHostKey, host) || !c.holds(ntfyTokenKey, token) {
		return false
	}
	var a, b any
	if yaml.Unmarshal(before, &a) != nil || yaml.Unmarshal(after, &b) != nil {
		return false
	}
	return reflect.DeepEqual(ntfyOthers(a), ntfyOthers(b))
}

func ntfyOthers(v any) any {
	switch m := v.(type) {
	case nil:
		return map[string]any{}
	case map[string]any:
		delete(m, ntfyHostKey)
		delete(m, ntfyTokenKey)
	case map[any]any:
		delete(m, ntfyHostKey)
		delete(m, ntfyTokenKey)
	}
	return v
}

func ntfyConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("can't find ntfy's client config: %w", err)
	}
	return filepath.Join(dir, "ntfy", "client.yml"), nil
}

type ntfyFile struct {
	path   string
	exists bool
	mode   uint32
	moded  bool
	cfg    *ntfyConfig
}

func loadNtfyFile(path string) (*ntfyFile, error) {
	nf := &ntfyFile{path: path}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		nf.cfg, _ = parseNtfyConfig(nil)
		return nf, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, &ntfyRefusal{"it isn't a regular file (slicc ntfy writes only a regular file there)"}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	text, err := io.ReadAll(io.LimitReader(f, ntfyMaxConfig+1))
	if err != nil {
		return nil, err
	}
	if len(text) > ntfyMaxConfig {
		return nil, &ntfyRefusal{"it is larger than 1 MiB"}
	}
	nf.exists = true
	nf.mode, nf.moded = fdMode(f)
	if nf.cfg, err = parseNtfyConfig(text); err != nil {
		return nil, err
	}
	return nf, nil
}

func (nf *ntfyFile) tighten() error {
	if nf.moded && nf.mode == ntfyPrivate {
		return nil
	}
	f, err := os.Open(nf.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return fdChmod(f, ntfyPrivate)
}

func saveNtfyFile(path, host, token string) (bool, error) {
	nf, err := loadNtfyFile(path)
	if err != nil {
		return false, err
	}
	text, err := nf.cfg.merged(host, token)
	if err != nil {
		return false, err
	}
	if nf.exists && bytes.Equal(text, nf.cfg.text) {
		return false, nf.tighten()
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".client.yml.")
	if err != nil {
		return false, err
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := fdChmod(tmp, ntfyPrivate); err != nil {
		return false, err
	}
	if _, err := tmp.Write(text); err != nil {
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	done = true
	return true, nil
}
