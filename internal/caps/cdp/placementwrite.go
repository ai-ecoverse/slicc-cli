package cdp

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"io"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const placementTick = 50 * time.Millisecond

func (r *Registry) PeerOrigins(fn func(*link.Link) string) {
	r.mu.Lock()
	r.peerOrigin = fn
	r.mu.Unlock()
}

func (r *Registry) sevenPeer(s relayStream) bool {
	ls, ok := s.(*link.Stream)
	if !ok || ls.Link() == nil {
		return false
	}
	r.mu.Lock()
	fn := r.peerOrigin
	r.mu.Unlock()
	if fn == nil {
		return false
	}
	origin := fn(ls.Link())
	return origin != "" && browser.IsSevenOrigin(origin, r.origins().Extra())
}

func (rl *relay) negotiatePlacement(requested bool, opened *Opened) {
	if !requested {
		return
	}
	rl.pageMu.Lock()
	defer rl.pageMu.Unlock()
	nonce, ok := rl.g.enablePlacement()
	if !ok {
		return
	}
	rl.nonce = nonce
	rl.placed.Store(true)
	opened.Placement = placementVersion
	opened.Nonce = hex.EncodeToString(nonce[:])
}

func (rl *relay) appendHeader(buf []byte, kind byte, gen, seq uint64) []byte {
	buf = append(buf, kind)
	buf = append(buf, rl.nonce[:]...)
	buf = binary.BigEndian.AppendUint64(buf, gen)
	return binary.BigEndian.AppendUint64(buf, seq)
}

func (rl *relay) barriersSize(gen uint64) int {
	return int(gen-rl.barrier) * barrierFrame
}

func (rl *relay) appendBarriers(buf []byte, gen uint64, seq *uint64) []byte {
	for next := rl.barrier + 1; next <= gen; next++ {
		*seq++
		buf = binary.BigEndian.AppendUint32(buf, placementHead)
		buf = rl.appendHeader(buf, placementBarrier, next, *seq)
	}
	return buf
}

func (rl *relay) appendMessage(buf, data []byte, gen uint64, seq *uint64, status, flags byte) []byte {
	*seq++
	buf = binary.BigEndian.AppendUint32(buf, uint32(messageHead+len(data)))
	buf = rl.appendHeader(buf, placementMessage, gen, *seq)
	buf = append(buf, status, flags)
	return append(buf, data...)
}

func (rl *relay) stampOf(in *ingressStamp, original, data []byte, gen uint64) (byte, byte) {
	got, ok := in.claim(original)
	if !ok {
		got, ok = rl.g.claimCarried(original)
	}
	if !ok {
		return stampLate, 0
	}
	var flags byte
	if bytes.Equal(data, got.raw) {
		flags = flagUnmodified
	}
	if got.gen != gen {
		return stampLate, flags
	}
	return got.status, flags
}

type pageFrames struct {
	bytes  []byte
	seq    uint64
	gen    uint64
	status byte
	flags  byte
	size   int
}

func (rl *relay) planLocked(original, data []byte, in *ingressStamp) pageFrames {
	if !rl.placed.Load() {
		return pageFrames{size: 4 + len(data)}
	}
	f := pageFrames{gen: rl.g.placementGen(false)}
	f.status, f.flags = rl.stampOf(in, original, data, f.gen)
	f.size = rl.barriersSize(f.gen) + 4 + messageHead + len(data)
	return f
}

func (rl *relay) buildLocked(f pageFrames, data []byte) pageFrames {
	if !rl.placed.Load() {
		f.bytes = pageFrame(data)
		return f
	}
	f.seq = rl.seq
	buf := rl.appendBarriers(make([]byte, 0, f.size), f.gen, &f.seq)
	f.bytes = rl.appendMessage(buf, data, f.gen, &f.seq, f.status, f.flags)
	return f
}

func (rl *relay) wroteLocked(f pageFrames, err error) {
	if !rl.placed.Load() {
		return
	}
	if err != nil {
		rl.kill("EPIPE: slicc couldn't write the placement stream")
		return
	}
	rl.seq, rl.barrier = f.seq, f.gen
}

func (rl *relay) emitLocked(original, data []byte, in *ingressStamp, publish bool, short error) error {
	f := rl.planLocked(original, data, in)
	reservation := rl.s.ReserveAllocation(f.size, false)
	if reservation == nil {
		rl.kill("ENOBUFS: shared HTTP/CDP allocation limit")
		return short
	}
	defer reservation.Release()
	f = rl.buildLocked(f, data)
	var w *publicationWrite
	if publish {
		w = rl.g.beginPublication(original, data)
	}
	n, err := rl.s.Write(f.bytes)
	if err == nil && n != len(f.bytes) {
		err = io.ErrShortWrite
	}
	if publish {
		rl.g.finishPublication(w, err == nil)
	}
	rl.wroteLocked(f, err)
	return err
}

func (rl *relay) syncBarriers(sample bool) {
	if !rl.placed.Load() {
		return
	}
	rl.pageMu.Lock()
	defer rl.pageMu.Unlock()
	gen := rl.g.placementGen(sample)
	if gen <= rl.barrier {
		return
	}
	f := pageFrames{seq: rl.seq, gen: gen, size: rl.barriersSize(gen)}
	reservation := rl.s.ReserveAllocation(f.size, false)
	if reservation == nil {
		rl.kill("ENOBUFS: shared HTTP/CDP allocation limit")
		return
	}
	defer reservation.Release()
	f.bytes = rl.appendBarriers(make([]byte, 0, f.size), gen, &f.seq)
	n, err := rl.s.Write(f.bytes)
	if err == nil && n != len(f.bytes) {
		err = io.ErrShortWrite
	}
	rl.wroteLocked(f, err)
}

func (rl *relay) watchPlacement(stop <-chan struct{}) {
	if !rl.placed.Load() {
		return
	}
	t := time.NewTicker(placementTick)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			rl.syncBarriers(true)
		case <-stop:
			return
		}
	}
}

func debuggerOverhead(placed bool, n int) int {
	if !placed {
		return 0
	}
	return n*messageHead + 8*barrierFrame
}

func splitFrames(plain []byte) [][]byte {
	var page [][]byte
	for len(plain) >= 4 {
		n := int(binary.BigEndian.Uint32(plain))
		if 4+n > len(plain) {
			break
		}
		page = append(page, plain[4:4+n])
		plain = plain[4+n:]
	}
	return page
}

func (rl *relay) debuggerFramesLocked(plain []byte) []byte {
	if !rl.placed.Load() {
		return plain
	}
	page := splitFrames(plain)
	gen := rl.g.currentPlacementLocked()
	seq := rl.seq
	size := rl.barriersSize(gen)
	for _, msg := range page {
		size += 4 + messageHead + len(msg)
	}
	buf := rl.appendBarriers(make([]byte, 0, size), gen, &seq)
	for _, msg := range page {
		buf = rl.appendMessage(buf, msg, gen, &seq, stampLate, 0)
	}
	rl.pendingDebugger = pageFrames{seq: seq, gen: gen}
	return buf
}
