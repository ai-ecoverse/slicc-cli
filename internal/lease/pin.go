package lease

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/pion/webrtc/v4"
)

func PinMatches(pc *webrtc.PeerConnection, pin string) bool {
	if pc == nil || pc.SCTP() == nil || pc.SCTP().Transport() == nil {
		return false
	}
	der := pc.SCTP().Transport().GetRemoteCertificate()
	if len(der) == 0 {
		return false
	}
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:]) == pin
}
