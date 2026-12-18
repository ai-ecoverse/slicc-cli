//go:build !linux && !darwin

package fs

import "os"

func birthOf(string) int64 { return 0 }

func fileBirth(*os.File) int64 { return 0 }
