//go:build !wasip1

package main

import (
	"fmt"
	"io"
)

const ntfyInside = `usage: slicc ntfy (only inside SLICC)

In SLICC's terminal, slicc ntfy gives ntfy a token for SLICC's gateway and
makes webhook URLs; slicc ntfy --help there lists its commands.
`

func runNtfy(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "--help" || a == "-h" {
			fmt.Fprint(stdout, ntfyInside)
			return 0
		}
	}
	fmt.Fprintln(stderr, "slicc ntfy: only inside SLICC: in SLICC's terminal it gives ntfy a token for SLICC's gateway and makes webhook URLs")
	return 2
}
