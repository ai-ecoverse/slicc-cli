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

func selectLeaseBrowser(out io.Writer) (string, error) {
	file, ok := out.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) || os.Getenv("TERM") == "dumb" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entries := browser.RunningSessions(ctx, browser.Options{})
	if len(entries) == 0 {
		fmt.Fprintln(out, "No running browser advertising a local debugging port was found. Use an existing browser endpoint, or cancel with Ctrl-C.")
		return "", nil
	}
	var endpoint string
	picked := false
	cfg := tui.Config{Entries: entries, Color: os.Getenv("NO_COLOR") == "", PickLease: func(e browser.Entry) {
		picked = true
		if e.Endpoint != nil {
			endpoint = e.Endpoint.CDP
		}
	}}
	if _, err := tea.NewProgram(tui.New(cfg), tea.WithInput(os.Stdin), tea.WithOutput(file)).Run(); err != nil {
		return "", err
	}
	if !picked {
		return "", errors.New("browser selection cancelled")
	}
	return endpoint, nil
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

func (cp *coldPair) askLinkLabel(holder string) (string, error) {
	digest := sha256.Sum256([]byte(holder))
	fallback := fmt.Sprintf("lease-%x", digest[:6])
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
