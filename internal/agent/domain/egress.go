package domain

import (
	"strconv"
	"time"

	"github.com/shopnexus/server/internal/platform/apperr"
)

// The states of an egress ask: asked while the turn's connection waits,
// then allowed, declined, or expired when the turn ended or no member
// answered in EgressWaitFor.
const (
	EgressAsked    = "asked"
	EgressAllowed  = "allowed"
	EgressDeclined = "declined"
	EgressExpired  = "expired"
)

// The scopes of an allowed host: this ask only, which the runtime keeps
// for the rest of the turn, or every later turn of the conversation.
const (
	EgressOnce         = "once"
	EgressConversation = "conversation"
)

// EgressWebReason is why the server allowed a host of a turn's web search
// results without a member.
const EgressWebReason = "a web search result"

// EgressWaitFor is how long a turn's connection waits for a member to
// answer an egress ask before it is declined.
const EgressWaitFor = 10 * time.Minute

// MaxEgressReason bounds a decline's reason, which the model reads.
const MaxEgressReason = 500

var (
	ErrEgressAskNotFound = apperr.New(apperr.KindNotFound, "agent_egress_ask_not_found",
		"no such egress ask, or not one of a conversation this member may open")
	ErrEgressAnswered = apperr.New(apperr.KindConflict, "agent_egress_answered",
		"the egress ask was answered already, or its turn ended")
	ErrEgressAnswerInvalid = apperr.New(apperr.KindInvalid, "agent_egress_answer_invalid",
		"allow takes a scope, once or conversation; a decline takes none")
	ErrHostNotFound = apperr.New(apperr.KindNotFound, "agent_host_not_found", "the conversation allows no such host")
)

// EgressHost is host and port as the runtime's Egress.Hosts takes them: a
// port other than 443 and 80 is named.
func EgressHost(host string, port int) string {
	if port == 443 || port == 80 || port == 0 {
		return host
	}
	return host + ":" + strconv.Itoa(port)
}
