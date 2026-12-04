//go:build !wasip1

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

func selectLeaseBrowser(ctx context.Context, out io.Writer) (browser.Entry, error) {
	file, ok := out.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) || os.Getenv("TERM") == "dumb" {
		return browser.Entry{}, nil
	}
	scan, cancel := context.WithTimeout(ctx, 3*time.Second)
	entries := browser.RunningSessions(scan, browser.Options{})
	cancel()
	if err := ctx.Err(); err != nil {
		return browser.Entry{}, err
	}
	if len(entries) == 0 {
		return browser.Entry{}, nil
	}
	var selected browser.Entry
	picked := false
	cfg := tui.Config{Entries: entries, Color: os.Getenv("NO_COLOR") == "", PickLease: func(e browser.Entry) {
		picked = true
		selected = e
	}}
	if _, err := tea.NewProgram(tui.New(cfg), tea.WithContext(ctx), tea.WithInput(os.Stdin), tea.WithOutput(file)).Run(); err != nil {
		return browser.Entry{}, err
	}
	if !picked {
		return browser.Entry{}, errors.New("browser selection cancelled")
	}
	return selected, nil
}

func (cp *coldPair) answer(prompt string) (string, error) {
	fmt.Fprint(cp.out, prompt)
	v, err := cp.rd.ReadSlice('\n')
	if err != nil {
		return "", fmt.Errorf("could not read pairing answer: %w", err)
	}
	return strings.TrimSpace(string(v)), nil
}

func (cp *coldPair) askBrowserOrigin() (string, error) {
	for {
		v, err := cp.answer("Enter the chosen browser's literal loopback HTTP origin: ")
		if err != nil {
			return "", err
		}
		if guarded.LocalEndpoint(v) {
			return v, nil
		}
		fmt.Fprintln(cp.out, "Use a local browser address such as http://127.0.0.1:9222 (not the page URL), or Ctrl-C to cancel.")
	}
}

func leasePairLabel(holder string) string {
	digest := sha256.Sum256([]byte(holder))
	return fmt.Sprintf("lease-%x", digest[:6])
}

func (cp *coldPair) askLinkLabel(holder string) (string, error) {
	fallback := leasePairLabel(holder)
	fmt.Fprintf(cp.out, "Name this pairing, or press Enter for %s.\n", fallback)
	for {
		v, err := cp.answer("Local link label: ")
		if err != nil {
			return "", err
		}
		if v == "" {
			return fallback, nil
		}
		v = strings.ToLower(v)
		if leaseLabel.MatchString(v) {
			fmt.Fprintln(cp.out, "Pairing label:", v)
			return v, nil
		}
		fmt.Fprintln(cp.out, "Start with a letter; use up to 48 letters, digits or hyphens. Try again or press Enter for the suggested name.")
	}
}
