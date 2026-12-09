package domain

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/source"
	"golang.org/x/text/unicode/norm"

	"github.com/shopnexus/server/internal/platform/apperr"
)

// A connector's transport: MCP's streamable HTTP, or HTTP with SSE.
const (
	TransportHTTP = "http"
	TransportSSE  = "sse"
)

// How a connector's last connect went.
const (
	ConnectorConnected = "connected"
	ConnectorFailed    = "failed"
)

// The kinds of an approval: a console API call, or a connector's tool.
const (
	ApprovalAPI = "api"
	ApprovalMCP = "mcp"
)

const (
	// ConnectFor bounds a connect and the list of the tools.
	ConnectFor = 20 * time.Second
	// TurnConnectFor bounds the reconnect a turn waits for.
	TurnConnectFor = 10 * time.Second
	// PingFor bounds the ping of a kept session before a turn uses it.
	PingFor = 3 * time.Second
	// SessionIdleFor is how long a replica keeps a session no turn used.
	SessionIdleFor = 15 * time.Minute
	// ApprovedCallFor bounds an approved call of a connector's tool.
	ApprovedCallFor = 2 * time.Minute
	// ClaimLostAfter is when a claimed call's answer can no longer come:
	// its approval fails with LostAnswer and is never run again.
	ClaimLostAfter = ApprovedCallFor + time.Minute
	// maxSourceName is the longest source a name gives.
	maxSourceName = 64
)

// LostAnswer is the error of an approved call whose answer was lost, as
// the console and the agent are told it.
const LostAnswer = "the call's outcome is not known: it was approved but its answer was lost"

// builtInSources are the commands a turn has beside its connectors'.
var builtInSources = []string{
	ToolSource, FilesSource, WebSource, api.MemorySource, api.SkillSource, api.GuardSource, api.EgressSource,
	api.PluginSource,
}

// SourceName is the command a connector's name gives: its letters and
// digits without accents, lowercase, other runs as one -; "" when that
// does not start with a letter.
func SourceName(name string) string {
	var b strings.Builder
	gap := false
	for _, r := range norm.NFD.String(strings.ToLower(name)) {
		switch {
		case r == 'đ':
			r = 'd'
		case unicode.Is(unicode.Mn, r):
			continue
		default:
		}
		if r > unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r)) {
			gap = b.Len() > 0
			continue
		}
		if gap {
			b.WriteByte('-')
			gap = false
		}
		b.WriteRune(r)
	}
	out := strings.TrimRight(b.String()[:min(b.Len(), maxSourceName)], "-")
	if !source.ValidName(out) {
		return ""
	}
	return out
}

// CheckSource refuses a source that is none, or a built-in command's.
func CheckSource(src string) error {
	switch {
	case src == "":
		return ErrConnectorInvalid.WithField("name", apperr.Invalid, "the name has no letter to make a command from")
	case slices.Contains(builtInSources, src):
		return ErrConnectorInvalid.WithField("name", apperr.NotAllowed, "the name makes a built-in command: "+src)
	default:
		return nil
	}
}

// hintFrom is the shortest token whose end a connector's view shows.
const hintFrom = 12

// TokenHint is the last 4 characters of a token, which a connector's view
// shows; none for a short token, whose end would give much of it away.
func TokenHint(token string) string {
	r := []rune(token)
	if len(r) < hintFrom {
		return ""
	}
	return string(r[len(r)-4:])
}

// CheckURL refuses an address with a ${...}, which the transport would
// fill as a variable.
func CheckURL(url string) error {
	if strings.Contains(url, "${") {
		return ErrConnectorInvalid.WithField("url", apperr.Invalid, "the address may not have ${")
	}
	return nil
}

var (
	ErrConnectorNotFound = apperr.New(apperr.KindNotFound, "ai_connector_not_found", "no such connector")
	ErrConnectorTaken    = apperr.New(apperr.KindConflict, "ai_connector_taken",
		"another connector has the command this name makes")
	ErrConnectorInvalid = apperr.New(apperr.KindInvalid, "ai_connector_invalid", "the connector is refused")
	// ErrApprovalConnectorOff refuses the approval of a tool call whose
	// connector is gone, off for the agent, or whose tool is off.
	ErrApprovalConnectorOff = apperr.New(apperr.KindConflict, "agent_approval_connector_off",
		"the connector is removed or off for this agent, or the tool is off; reject it instead")
)
