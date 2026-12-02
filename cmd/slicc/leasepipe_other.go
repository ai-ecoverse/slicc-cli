//go:build !unix && !wasip1

package main

import "errors"

func preparePairPipe(_ int) error { return errors.New("pairing reply pipes need Unix") }
