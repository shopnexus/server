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
	// maxSourceName is the longest source a name gives.
	maxSourceName = 64
)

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

// TokenHint is the end of a token a connector's view shows.
func TokenHint(token string) string {
	r := []rune(token)
	return string(r[max(0, len(r)-4):])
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
