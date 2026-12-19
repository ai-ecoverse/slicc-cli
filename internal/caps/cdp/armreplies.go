package cdp

type armReply struct {
	nav      *navTarget
	target   string
	session  string
	replySid string
	id       int64
	reply    []byte
}

func (g *guard) parkUntilArmedLocked(target, session, replySid string, id int64, reply []byte) bool {
	nt := g.navTargets[target]
	if !attachReplyAfterNavFetch() || nt == nil || nt.worker || nt.done || nt.fetchArmed {
		return false
	}
	g.armReplies = append(g.armReplies, armReply{nav: nt, target: target, session: session, replySid: replySid, id: id, reply: reply})
	return true
}

func (g *guard) releaseArmRepliesLocked() [][]byte {
	if len(g.armReplies) == 0 {
		return nil
	}
	var out [][]byte
	kept := g.armReplies[:0]
	for _, r := range g.armReplies {
		s := g.sessions[r.session]
		switch {
		case s == nil || s.refused || g.refused[r.session] || g.gone[r.session]:
			out = append(out, refusal(r.id, r.replySid, refusedTarget))
		case g.navTargets[r.target] != r.nav || r.nav.done || r.nav.fetchArmed:
			out = append(out, r.reply)
		default:
			kept = append(kept, r)
		}
	}
	clear(g.armReplies[len(kept):])
	g.armReplies = kept
	return out
}
