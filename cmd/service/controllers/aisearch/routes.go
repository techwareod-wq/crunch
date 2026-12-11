package aisearch

import (
	"net/http"

	"github.com/atharva-ng/crunch/internal/authz"
	"github.com/atharva-ng/crunch/internal/config"
	"github.com/atharva-ng/crunch/internal/middleware"
	"github.com/atharva-ng/crunch/internal/ratelimit"
	"github.com/atharva-ng/crunch/internal/services/aiSearchService"
)

// Handle registers AI search (spec 05): the public natural-language search
// (open to anonymous visitors; WithOptionalJWT still identifies a signed-in
// caller) and the superuser embedding backfill. Nothing is registered while
// the feature flag (warehousehub.aisearch.enabled) is off.
func Handle(appCtx *config.AppContext) {
	if !appCtx.Config.Values.WarehouseHub.AISearch.Enabled {
		return
	}

	rl := appCtx.Config.RateLimit
	limit := limiterFromEnv(ratelimit.Resolver{ProxySecret: rl.ProxySecret, TrustProxyHeaders: rl.TrustProxyHeaders})

	// Request order: deserialize, optional sign-in, query check (querycheck.go),
	// then the per-user / per-IP / global limit (ratelimit.go), so a rejected
	// query spends no quota and a refused request never reaches the LLM.
	middleware.Handle("/v1/public/search/ai", http.HandlerFunc(HandleSearch)).
		With(limit.middleware).
		With(checkQuery(envPositiveInt("AISEARCH_MAX_QUERY_CHARS", defaultMaxQueryChars))).
		WithOptionalJWT().
		With(middleware.DeserializeJson[aiSearchService.Request]()).
		WithMethods(http.MethodPost).
		With(appCtx.Middleware()).
		AllowCORS().
		WithLogEnabled()

	middleware.Handle("/v1/admin/aisearch/reembed-all", http.HandlerFunc(HandleReembedAll)).
		WithAdminAuthorization(authz.PermSuperuser).
		WithJWTAuthentication().
		WithMethods(http.MethodPost).
		With(appCtx.Middleware()).
		AllowCORS().
		WithLogEnabled()
}
