package fs

import "sync/atomic"

var interleave atomic.Pointer[func(point, path string)]

func SetInterleave(f func(point, path string)) {
	if f == nil {
		interleave.Store(nil)
		return
	}
	interleave.Store(&f)
}

func at(point, path string) {
	if f := interleave.Load(); f != nil {
		(*f)(point, path)
	}
}
