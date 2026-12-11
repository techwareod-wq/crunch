package middleware

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"

	"github.com/atharva-ng/crunch/internal/models"
)

// The frontend's hardcoded admin login. Its server (never the browser) sends
// adminServiceToken as the bearer token in place of a Clerk JWT, and the call
// runs as adminServiceEmail — a real, active admin/superuser row — so the
// normal permission checks and the admin audit trail apply unchanged.
// Configured once at boot; empty = off.
var (
	adminServiceToken string
	adminServiceEmail string
)

const minAdminServiceTokenLen = 32

// SetAdminServiceLogin turns the service login on (both set) or off (both
// empty). Call once at startup, before serving. An invalid config returns an
// error and leaves the login off.
func SetAdminServiceLogin(token, email string) error {
	token, email = strings.TrimSpace(token), strings.ToLower(strings.TrimSpace(email))
	adminServiceToken, adminServiceEmail = "", ""
	if token == "" && email == "" {
		return nil
	}
	if token == "" || email == "" {
		return fmt.Errorf("ADMIN_SERVICE_TOKEN and ADMIN_SERVICE_EMAIL must be set together")
	}
	if len(token) < minAdminServiceTokenLen {
		return fmt.Errorf("ADMIN_SERVICE_TOKEN must be at least %d characters", minAdminServiceTokenLen)
	}
	adminServiceToken, adminServiceEmail = token, email
	return nil
}

func isAdminServiceToken(token string) bool {
	return adminServiceToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(adminServiceToken)) == 1
}

// adminServiceContext resolves the configured staff account. Fails closed: the
// account must exist, be active, and still hold panel access.
func adminServiceContext(r *http.Request) (context.Context, error) {
	found, user, err := models.FindUserByEmail(r.Context(), adminServiceEmail)
	if err != nil {
		return nil, fmt.Errorf("admin service user lookup: %w", err)
	}
	if !found {
		return nil, fmt.Errorf("admin service user %q not found or deactivated", adminServiceEmail)
	}
	if user.Role != models.RoleAdmin && user.Role != models.RoleSuperuser {
		return nil, fmt.Errorf("admin service user %q is not staff", adminServiceEmail)
	}
	ctx := context.WithValue(r.Context(), UserContextKey, user)
	ctx = context.WithValue(ctx, UserEmailKey, user.Email)
	ctx = context.WithValue(ctx, AuthTypeKey, JWTAuthIdentifier)
	return ctx, nil
}
