package domain

import (
	"regexp"
	"slices"
	"strings"

	"github.com/shopnexus/server/internal/platform/apperr"
)

// The limits on a conversation's secrets, the agent runtime's for a turn.
const (
	MaxSecrets     = 20
	MinSecretBytes = 8
	MaxSecretBytes = 4 << 10
	MaxSecretName  = 64
)

var secretNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// reservedSecretNames are variables the runtime or the shell sets in the
// sandbox, which a secret may not replace.
var reservedSecretNames = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "PWD", "OLDPWD", "TMPDIR", "TERM", "LANG", "LC_ALL", "IFS", "PS1",
	"PS2", "PS4", "ENV", "CDPATH", "HOSTNAME", "SHLVL", "PROMPT_COMMAND", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
	"ALL_PROXY", "NODE_USE_ENV_PROXY", "PIP_INDEX_URL", "UV_INDEX_URL", "NPM_CONFIG_REGISTRY", "GOPROXY",
	"GOFLAGS", "SSL_CERT_FILE", "PYTHONPATH",
}

var (
	ErrSecretInvalid = apperr.New(apperr.KindInvalid, "agent_secret_invalid",
		"a secret's name is capitals, digits and underscores, not one the sandbox or the guard sets, and its value 8 B to 4 KB")
	ErrSecretsFull    = apperr.New(apperr.KindConflict, "agent_secrets_full", "a conversation holds at most 20 secrets")
	ErrSecretNotFound = apperr.New(apperr.KindNotFound, "agent_secret_not_found", "the conversation has no such secret")
	ErrHiddenNotFound = apperr.New(apperr.KindNotFound, "agent_hidden_not_found",
		"the conversation has no such hidden value, or it was erased")
)

// CheckSecret says whether name and value may be a secret of a
// conversation.
func CheckSecret(name, value string) error {
	if len(name) > MaxSecretName || !secretNamePattern.MatchString(name) || ReservedSecretName(name) || GuardName(name) ||
		len(value) < MinSecretBytes || len(value) > MaxSecretBytes {
		return ErrSecretInvalid
	}
	return nil
}

// ReservedSecretName says whether the runtime or the shell sets name.
func ReservedSecretName(name string) bool {
	for _, p := range []string{"LD_", "BASH_", "AGENT_", "DEN_"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return slices.Contains(reservedSecretNames, name)
}
