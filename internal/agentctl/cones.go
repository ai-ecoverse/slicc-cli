package agentctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

const conesEvent = "cones"

const minConePrefix = 8

var (
	ErrNoCones    = errors.New("this SLICC instance can't list or address its cones; update it, or leave out --cone to reach the cone its tab shows")
	ErrUntargeted = errors.New("this SLICC instance didn't confirm the cone; nothing was sent to it")
	ErrAbortAside = errors.New("this SLICC instance didn't confirm the cone it aborted; it may have aborted the cone its tab shows instead")
)

type Cone struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Queued int    `json:"queued"`
}

type ConeList struct {
	Instance struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"instance"`
	Shown      string `json:"shown"`
	ReportedAt int64  `json:"reportedAt"`
	Cones      []Cone `json:"cones"`

	Raw map[string]json.RawMessage `json:"-"`
}

type conesOpen struct {
	Kind string `json:"kind"`
	Op   string `json:"op"`
}

type NoConeError struct{ Selector string }

func (e *NoConeError) Error() string {
	return fmt.Sprintf("no cone %q in this SLICC instance (slicc agents --cones lists them)", OneLineFull(e.Selector))
}

type AmbiguousConeError struct {
	Selector string
	IDs      []string
}

func (e *AmbiguousConeError) Error() string {
	return fmt.Sprintf("%d cones match %q (%s); give the id of one", len(e.IDs), OneLineFull(e.Selector), strings.Join(e.IDs, ", "))
}

type GoneConeError struct {
	ID      string
	Message string
}

func (e *GoneConeError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("cone %s: %s", e.ID, e.Message)
	}
	return fmt.Sprintf("SLICC has no cone %s now", e.ID)
}

func parseCones(b []byte) (ConeList, error) {
	var c ConeList
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("SLICC sent a cone list that isn't JSON: %w", err)
	}
	raw, err := rawObject(b, "a cone list")
	if err != nil {
		return c, err
	}
	if _, ok := raw["cones"]; !ok {
		return c, errors.New("SLICC sent a cone list without cones")
	}
	c.Raw = raw
	return c, nil
}

func conesErr(err error) error {
	err = snapshotErr(err, ErrNoCones, "no cones")
	var unavailable *UnavailableError
	if errors.As(err, &unavailable) && !strings.Contains(unavailable.Message, "not running") {
		return ErrNoCones
	}
	return err
}

func Cones(ctx context.Context, l Link) (ConeList, error) {
	st, err := openSnapshots(ctx, l, conesOpen{Kind: Kind, Op: "cones"}, conesEvent, parseCones, conesErr)
	if err != nil {
		return ConeList{}, err
	}
	_ = st.Close()
	return st.First, nil
}

func ConesLine(c ConeList, schema int, received time.Time) []byte {
	return SnapshotLine(conesEvent, c.Raw, schema, received)
}

func ResolveCone(list ConeList, sel string) (Cone, error) {
	for _, c := range list.Cones {
		if c.ID != "" && c.ID == sel {
			return c, nil
		}
	}
	matches := []func(Cone) bool{
		func(c Cone) bool { return c.Name == sel },
		func(c Cone) bool { return strings.EqualFold(c.Name, sel) },
	}
	if len(sel) >= minConePrefix {
		matches = append(matches, func(c Cone) bool { return strings.HasPrefix(c.ID, sel) })
	}
	for _, match := range matches {
		if c, ok, err := uniqueCone(list, sel, match); ok {
			return c, err
		}
	}
	return Cone{}, &NoConeError{Selector: sel}
}

func uniqueCone(list ConeList, sel string, match func(Cone) bool) (Cone, bool, error) {
	var found []Cone
	for _, c := range list.Cones {
		if c.ID != "" && match(c) {
			found = append(found, c)
		}
	}
	switch len(found) {
	case 0:
		return Cone{}, false, nil
	case 1:
		return found[0], true, nil
	}
	ids := make([]string, len(found))
	for i, c := range found {
		ids[i] = OneLineFull(c.ID)
	}
	return Cone{}, true, &AmbiguousConeError{Selector: sel, IDs: ids}
}

func ConeLabel(c Cone) string {
	if name := OneLineFull(c.Name); name != "" {
		return fmt.Sprintf("%s (%s)", name, OneLineFull(c.ID))
	}
	return OneLineFull(c.ID)
}

func RenderCones(w io.Writer, c ConeList, now time.Time) {
	name := OneLineFull(c.Instance.Name)
	if name == "" {
		name = "SLICC"
	}
	n := len(c.Cones)
	noun := "cones"
	if n == 1 {
		noun = "cone"
	}
	if c.ReportedAt > 0 {
		fmt.Fprintf(w, "%s: %d %s (reported %s ago)\n", name, n, noun, Ago(now.Sub(time.UnixMilli(c.ReportedAt))))
	} else {
		fmt.Fprintf(w, "%s: %d %s\n", name, n, noun)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tQUEUED\tSHOWN")
	for _, cone := range c.Cones {
		shown := ""
		if cone.ID != "" && cone.ID == c.Shown {
			shown = "*"
		}
		id, label, status := OneLineFull(cone.ID), OneLineFull(cone.Name), OneLineFull(cone.Status)
		if id == "" {
			id = "-"
		}
		if label == "" {
			label = "-"
		}
		if status == "" {
			status = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", id, label, status, cone.Queued, shown)
	}
	_ = tw.Flush()
}

func coneErr(err error, cone string) error {
	code, msg, remote := remoteCode(err)
	if m, ok := linkMessage(err); ok && msg == "" {
		msg = m
	}
	switch {
	case !remote || cone == "":
	case code == "ENOENT":
		return &GoneConeError{ID: cone, Message: msg}
	case code == "EACCES" && msg != "":
		return &RefusedError{Message: msg}
	}
	return mapErr(err)
}

func confirmed(opened json.RawMessage, cone string) bool {
	if cone == "" {
		return true
	}
	var o struct {
		Cone string `json:"cone"`
	}
	return json.Unmarshal(opened, &o) == nil && o.Cone == cone
}
