package cli

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// readOnlyRole is what a write gets from a login approved by someone whose
// role in the team is read-only (a Viewer's token has the read abilities only).
const readOnlyRole = "your role in this team is read-only; ask an owner or admin"

// writeAbilities are the abilities of a login that change something.
var writeAbilities = []string{"sources:write", "deploys:write", "sourcemaps:write"}

// readOnly says whether the saved login is a read-only role's: its abilities
// are known and none of them writes.
func (s *session) readOnly() bool {
	return s.tokenFrom == "config" && len(s.cfg.Abilities) > 0 && !hasWriteAbility(s.cfg.Abilities)
}

func hasWriteAbility(abilities []string) bool {
	for _, ability := range abilities {
		if slices.Contains(writeAbilities, ability) {
			return true
		}
	}

	return false
}

// mayWrite stops a write before it is sent when the saved login can't make
// it. A token from the environment or --token is left to the API to judge.
func (c *client) mayWrite(ability string) error {
	if c.tokenFrom != "config" || len(c.abilities) == 0 || slices.Contains(c.abilities, ability) {
		return nil
	}

	if !hasWriteAbility(c.abilities) {
		return failure("%s", readOnlyRole)
	}

	return failure("this login doesn't have the %s ability: run tailcove login again", ability)
}

// explain turns the API's 403 into what to do about it: a read-only role,
// a role without access, or a token made without the ability. Any other
// refusal, a plan's limit say, keeps the API's own words.
func (c *client) explain(err error, ability string) error {
	var refused *apiError
	if !errors.As(err, &refused) || refused.status != http.StatusForbidden {
		return err
	}

	message := strings.ToLower(refused.message)

	switch {
	case strings.Contains(message, "read-only"):
		refused.plain = readOnlyRole
	case strings.Contains(message, "no access"):
		refused.plain = "your role in this team gives no access to its data; ask an owner or admin"
	case !strings.Contains(message, "invalid ability"):
	case c.tokenFrom == "--token":
		refused.plain = fmt.Sprintf("the token given with --token doesn't have the %s ability: make one that does under Settings, API tokens", ability)
	case c.tokenFrom != "config":
		refused.plain = fmt.Sprintf("the token in %s doesn't have the %s ability: make one that does under Settings, API tokens", c.tokenFrom, ability)
	case len(c.abilities) > 0 && hasWriteAbility(c.abilities):
		refused.plain = fmt.Sprintf("this login doesn't have the %s ability: run tailcove login again", ability)
	default:
		// A login's token lacks an ability only when whoever approved it had a read-only role.
		refused.plain = readOnlyRole
	}

	return err
}

// notFound names the source when the API answers 404: a wrong id, or a
// source this token's owner can't see.
func notFound(err error, source sourceInfo) error {
	var refused *apiError
	if errors.As(err, &refused) && refused.status == http.StatusNotFound && refused.plain == "" {
		refused.plain = fmt.Sprintf("there's no source %s that this token can see (HTTP 404)", source.label())
	}

	return err
}
