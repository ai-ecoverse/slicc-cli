package framebuster

import "sync"

const maxCredentialed = 16384

var credentialed = struct {
	sync.Mutex
	ids   map[string]struct{}
	order []string
}{ids: map[string]struct{}{}}

func credential(id string) {
	if id == "" {
		return
	}
	credentialed.Lock()
	defer credentialed.Unlock()
	if _, ok := credentialed.ids[id]; ok {
		return
	}
	credentialed.ids[id] = struct{}{}
	credentialed.order = append(credentialed.order, id)
	for len(credentialed.order) > maxCredentialed {
		delete(credentialed.ids, credentialed.order[0])
		credentialed.order = credentialed.order[1:]
	}
}

func Credentialed(id string) bool {
	if id == "" {
		return false
	}
	credentialed.Lock()
	defer credentialed.Unlock()
	_, ok := credentialed.ids[id]
	return ok
}

var framed = struct {
	sync.Mutex
	ids map[string]int
}{ids: map[string]int{}}

func frame(id string, on bool) {
	if id == "" {
		return
	}
	framed.Lock()
	defer framed.Unlock()
	if on {
		framed.ids[id]++
		return
	}
	if framed.ids[id]--; framed.ids[id] <= 0 {
		delete(framed.ids, id)
	}
}

func Framed(targetID string) bool {
	if targetID == "" {
		return false
	}
	framed.Lock()
	defer framed.Unlock()
	return framed.ids[targetID] > 0
}

func AnyFramed() bool {
	framed.Lock()
	defer framed.Unlock()
	return len(framed.ids) > 0
}
