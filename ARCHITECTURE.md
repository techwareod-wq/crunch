# crunch — Architecture

This document describes how the crunch backend is put together, and the conventions a new module must follow so it reads as if the same team wrote it. It reflects the code as of branch `feature/search-hardening` (Nov 2026). Where the README and the code disagree, the code wins.

> **Scope note: there is no frontend in this repository.** The WarehouseHub frontend (public site + `/admin` panel) lives in a separate repo. Section 13 covers only the contract this backend gives it. Design tokens, the component library, page/layout patterns and frontend state handling must be documented in the frontend repo.

---

## 1. Stack and versions

| Concern | Choice | Version / source |
|---|---|---|
| Language | Go | `go 1.25.0` (`go.mod`); Docker builds with `golang:1.25-alpine`, runs on `alpine:3.20` |
| HTTP | Standard library `net/http` + `http.DefaultServeMux`, no router framework | — |
| Database | MongoDB via `go.mongodb.org/mongo-driver` **v1** | v1.17.9 (Atlas in prod; Atlas Vector Search for embeddings) |
| Auth | Clerk (`github.com/clerk/clerk-sdk-go/v2`) | v2.5.1 |
| Webhook signatures | Svix (`github.com/svix/svix-webhooks`) | v1.92.2 |
| Queue | AWS SQS (`aws-sdk-go-v2/service/sqs`); ElasticMQ locally | v1.42.25 |
| Object storage | AWS S3 (`aws-sdk-go-v2/service/s3`), public bucket behind CloudFront | v1.96.2 |
| Config | `joho/godotenv` (`.env`) + `gopkg.in/yaml.v3` (`values/<env>/values.yaml`) | v1.5.1 / v3.0.1 |
| Input sanitizing | `microcosm-cc/bluemonday` (StrictPolicy) | v1.0.27 |
| Phone numbers | `nyaruka/phonenumbers` (E.164, default region IN) | v1.8.1 |
| Logging | stdlib `log/slog`, JSON to stdout | — |
| LLM | Anthropic Messages API (default) or Groq (OpenAI-compatible), via hand-written HTTP clients | `internal/providers/impl/llm/*` |
| Embeddings | Voyage AI | `internal/providers/impl/embed/voyage` |
| Geocoding | Google Geocoding API | `internal/providers/impl/geocode` |
| Tests | stdlib `testing` + `net/http/httptest` only. **No testify, no gomock.** | — |
| CI | GitHub Actions: `gofmt -l` gate, `go vet`, `go build`, `go test` | `.github/workflows/ci.yml`, `ci-cd.yml` (ECR push via OIDC) |

---

## 2. Folder structure

```
cmd/
  service/                 the HTTP API binary (main)
    app-service.go         main(): config → routes → async handler → cron → server
    app_context.go         ProvideAppContext: config, Clerk key, Mongo connect, EnsureXIndexes, DI
    controllers/<feature>/ HTTP layer: routes.go (registration) + handlers.go
    providers/             DI wiring: InjectDefaultProviders / InjectDefaultServices / BuildAsyncHandler / BuildCronScheduler
  superuser/               CLI: promote users to superuser (dry run unless -apply)
  pincodes/, whaismoke/    one-off CLIs (pincode import, smoke test)
  seedwarehouses/          (untracked) seeding CLI

internal/
  config/                  AppConfig (env), Values (YAML), AppContext + InternalServices
  middleware/              route registry + chainable middleware + response helpers
  authz/                   roles → permissions (admin surface) and features (visitor surface)
  errors/                  package apperrors: *Error{Code, Message, ErrCode, Data} + shared sentinels
  models/                  ALL Mongo access: structs, collection names, indexes, queries
  services/<name>Service/  business logic, one package tree per domain (see §4)
  providers/
    interfaces/            interfaces for external systems (S3, Queue, Dispatcher, LlmService, Embedder, Geocoder, Clerk…)
    impl/<provider>/       concrete clients
  warehousehub/
    domain/                pure domain rules: evaluator, validators, units, change-log types, Actor
    changelog/             change_log writer (Mongo + in-memory for tests)
  cron/                    scheduler, claims, job specs; jobs_*.go define jobs
  pipeline/                ProcessType + DAG helper for multi-step async jobs
  dto/                     cross-cutting DTOs (LLM, S3)
  util/log/                the global slog logger
  utils/                   small helpers (phone, url, strings, s3)

values/{integration,production}/values.yaml   per-env tunables (no secrets)
deploy/                    deploy scripts, AWS setup, Atlas index notes
scripts/local/             local Mongo + ElasticMQ runner (run.sh, queue.sh)
```

---

## 3. Request lifecycle

```
HostGuard (whole mux)
  └─ route chain, outermost first:
     WithLogEnabled → AllowCORS → [rate limiter] → appCtx.Middleware() → WithMethods
       → DeserializeJson[T] → WithJWTAuthentication / WithOptionalJWT
       → WithFeature(...) | WithAdminAuthorization(...) → handler
         → InternalServices.<X>Service (interface) → store.Store (interface) → models.* → Mongo
```

**Middleware wraps outward, so the last one chained runs first.** Routes are written innermost first. Because of that, the request body is decoded and sanitized *before* JWT verification runs. Every route in the repo is written this way; keep it consistent.

The registry (`middleware.Handle`) keys on **path only** and panics on a duplicate path. Two verbs cannot have different handlers on the same path, so the codebase uses suffix paths (`/v1/admin/enquiries/status`, `/…/assign`, `/…/notes`) and `POST` for every mutation. There are no path parameters: ids go in the query string (`?id=`) for GETs and in the JSON body for POSTs.

### URL namespaces

| Prefix | Who | Gate |
|---|---|---|
| `/health` | probes | none; always bypasses HostGuard |
| `/v1/public/*` | signed-in visitors | `WithJWTAuthentication` + `WithFeature(authz.FeatureX)`. The finder is the exception: anonymous via `WithOptionalJWT` plus a per-IP limiter |
| `/v1/user/*`, `/v1/me/*` | any signed-in user | JWT (+ `FeatureAccess` for writes) |
| `/v1/admin/*` | staff | `WithAdminAuthorization(perm...)` + JWT, always audited |
| `/v1/webhooks/*` | third parties | signature verification inside the handler (Svix) |

---

## 4. End-to-end example: enquiries

Enquiries is the smallest complete slice: a public write, admin reads, CAS writes, change log, account-deletion cleaner and both test types. Copy it when you start a new module. `catalogService` is the larger reference.

### 4.1 Model: `internal/models/enquiry.go`

- Collection name constant in `internal/models/collections.go` (`enquiriesCollection = "enquiries"`, snake_case plural).
- Struct with **both** tags: `bson` is snake_case and `json` is camelCase. Internal fields use `json:"-"` (`IdempotencyKey`, `DeletedAt`).
- Status/enum values are untyped `const` strings in the model file (`EnquiryNew`, `CloseWon`, …).
- A private collection accessor: `func enquiries() *mongo.Collection { return Collection(enquiriesCollection) }`.
- `EnsureEnquiryIndexes(ctx) error`, registered in the list in `cmd/service/app_context.go`. Indexes are created at boot, idempotently. Atlas Search/Vector indexes are documented in `deploy/ATLAS_INDEXES.md`.
- Query functions are package-level and named `Verb + Entity [+ By…]`: `InsertEnquiry`, `FindEnquiryByID`, `ReplaceEnquiry`, `PushEnquiryNote`, `ListEnquiries`, `SoftDeleteUserEnquiries`.
- They return model sentinels (`internal/models/errors.go`): `ErrNotFound`, `ErrDuplicateKey`, `ErrVersionConflict`. Shared helpers `findOneDoc[T]`, `insertDoc` and `casReplaceByKey` (in `attribute_node.go`) do the mapping.
- Optimistic concurrency: a replace filters on `updated_at` (or `version`), and `MatchedCount == 0` means `ErrVersionConflict`. Timestamps are truncated to milliseconds so the value a client reads back matches the CAS filter.
- Soft delete: a `deleted_at` pointer, with `notDeleted` merged into read filters.

```go
func ReplaceEnquiry(ctx context.Context, e *Enquiry, expectedUpdatedAt time.Time) error {
	res, err := enquiries().ReplaceOne(ctx, bson.M{"_id": e.ID, "updated_at": expectedUpdatedAt, "deleted_at": notDeleted}, e)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return ErrVersionConflict
	}
	return nil
}
```

> Older user-domain code (`models/user.go`, `models/db.go`) returns `(found bool, *T, error)` and `UpdateOne` returns a formatted error on no match. New code should use the WarehouseHub style (`*T, error` with `ErrNotFound`).

### 4.2 Service package: `internal/services/enquiryService/`

```
enquiryService/
  service.go      package doc, request types (XRequest), result types, the EnquiryService interface, ProcessType consts
  errors.go       ErrNotFound (= models.ErrNotFound), ValidationError + Invalidf, ErrStale, other domain sentinels
  store/store.go  Store interface + `type store struct{}` that forwards one-to-one to models.*
  service/        `type svc struct`, NewService(...), implementation files, *_test.go, mem fake
  dto/            response shapes that aren't raw models (EnquiryDetail, CSV writer)
```

Interface, in `service.go`:

```go
type EnquiryService interface {
	Submit(ctx context.Context, user *models.User, req SubmitRequest) (SubmitResult, error)
	List(ctx context.Context, f models.EnquiryFilter, page, limit int) ([]models.Enquiry, int64, error)
	SetStatus(ctx context.Context, actor domain.Actor, req StatusRequest) (*models.Enquiry, error)
	// ...
	Cleaner() accountService.DataCleaner
}
```

Implementation conventions (`service/service.go`):

- `var _ enquiryService.EnquiryService = (*svc)(nil)` compile-time check.
- Dependencies are injected through the constructor. Config is passed as typed values blocks, and the service captures them as closures (`cfg func() config.EnquiriesValues`). `now func() time.Time` is there so tests can control time.
- **Validation lives in the service**, not the handler. Validation failures return `enquiryService.Invalidf("…")` with a human-readable message that includes the limits (`"message must be %d to %d characters"`). Field limits are named `const`s at the top of the file, and tunable limits come from values with a fallback when they are ≤ 0.
- Strings arrive HTML-escaped by the deserializer. The service calls `html.UnescapeString` and then trims or collapses whitespace (`clean()`).
- Store errors are translated into service errors (`models.ErrVersionConflict` → `enquiryService.ErrStale`).
- Every staff write records a change-log entry: `s.log.Record(ctx, domain.ChangeEntry{Entity, EntityID, Action, Actor, Before, After, Meta})`.
- Staff identity is passed as `domain.Actor{UserID, Email}`, not as `*models.User`.

### 4.3 Wiring

1. Add a field to `config.InternalServices` (`internal/config/context.go`).
2. Build it in `providers.InjectDefaultServices` (`cmd/service/providers/providers.go`):
   ```go
   appCtx.InternalServices.EnquiryService = enquirysvc.NewService(
       enquirystore.NewStore(), changelog.New(), appCtx.Config.Values.WarehouseHub, appCtx.Config.AWS)
   ```
   If the service holds user data, add its `Cleaner()` to the `accountsvc.NewService` cleaner list.
3. Call `<feature>.Handle(appCtx)` from `loadAppAPIs` in `cmd/service/app-service.go`.

### 4.4 Controller: `cmd/service/controllers/enquiries/`

`routes.go`:

```go
middleware.Handle("/v1/admin/enquiries/status", http.HandlerFunc(HandleStatus)).
	WithAdminAuthorization(authz.PermEditor).               // inner: permission + audit
	WithJWTAuthentication().                                // Clerk verify, user in ctx
	With(middleware.DeserializeJson[enquiryService.StatusRequest]()).
	WithMethods(http.MethodPost).
	With(appCtx.Middleware()).                              // AppContext in ctx
	AllowCORS().
	WithLogEnabled()                                        // outer
```

`handlers.go` has a fixed set of package-local helpers that every controller repeats:

```go
func service(r *http.Request) enquiryService.EnquiryService {
	return config.GetAppContext(r).InternalServices.EnquiryService
}

func badRequest(w http.ResponseWriter, r *http.Request, msg string) {
	middleware.SendJSONError(w, r, &apperrors.Error{Code: http.StatusBadRequest, Message: msg, ErrCode: "invalid"})
}

func actorOf(r *http.Request) domain.Actor { /* from middleware.GetUserFromContext */ }

// send maps service errors to HTTP — the ONLY place this mapping happens.
func send(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	var ve *enquiryService.ValidationError
	switch {
	case err == nil:
		middleware.SendJSONResponse(w, r, status, v)
	case errors.As(err, &ve):
		badRequest(w, r, ve.Msg)
	case errors.Is(err, enquiryService.ErrStale):
		middleware.SendJSONError(w, r, &apperrors.Error{Code: http.StatusConflict, Message: err.Error(), ErrCode: "version_conflict"})
	case errors.Is(err, enquiryService.ErrNotFound):
		middleware.SendJSONError(w, r, apperrors.ErrNotFound)
	default:
		middleware.GetLogger(r).Error("enquiry request failed", "error", err)
		middleware.SendJSONError(w, r, apperrors.ErrInternal)
	}
}
```

A handler pulls the decoded body from context, calls the service and passes the result straight to `send`:

```go
func HandleStatus(w http.ResponseWriter, r *http.Request) {
	req, ok := r.Context().Value(middleware.DeserializerContextKey).(enquiryService.StatusRequest)
	if !ok {
		middleware.SendJSONError(w, r, apperrors.ErrInvalidRequestBody)
		return
	}
	e, err := service(r).SetStatus(r.Context(), actorOf(r), req)
	send(w, r, http.StatusOK, e, err)
}
```

Handlers only parse transport details: query params, pagination (`?page=` from 1 and `?limit=` bounded by `values` `ListDefault`/`ListMax`), ids (`primitive.ObjectIDFromHex`) and dates (RFC 3339 or `YYYY-MM-DD`). Paginated lists return `page[T]{Items, Page, Limit, Total}`.

---

## 5. Auth and roles

### 5.1 Token verification (`internal/middleware/jwt.go`)

- `clerk.SetKey(CLERK_SECRET_KEY)` runs at boot (`app_context.go`). Startup fails if the key is empty.
- `WithJWTAuthentication()` expects a case-insensitive `Bearer <token>` header and calls `clerkjwt.Verify` (Clerk SDK, JWKS-backed). `claims.Subject` is the Clerk user id.
- The local user is resolved by `clerk_id`:
  - Found and `deactivated_at` set: **401**, so a deleted account can't be revived by a still-valid session.
  - Not found: a stub user is created **lazily** (`role: user`), with email and name fetched from the Clerk API. A duplicate-key race against the webhook is handled by re-reading the winning record (unique index on `clerk_id`).
- Context values: `UserContextKey` (`*models.User`), `UserEmailKey`, `AuthTypeKey`. Read them with `middleware.GetUserFromContext(r)`, which **panics** if auth wasn't chained (deliberately), or `GetOptionalUserFromContext(r)` for optional routes.
- Every auth failure returns `ErrInvalidOrExpiredToken` (401). The reason is logged, never returned.
- `WithOptionalJWT()`: if a token is present and valid, the user is attached. Otherwise the request continues anonymously and never gets a 401.

### 5.2 User sync (`cmd/service/controllers/webhooks/clerk_handler.go`)

`POST /v1/webhooks/clerk` caps the body (`values.webhooks.maxClerkBodyBytes`) and verifies the Svix signature with `CLERK_WEBHOOK_SECRET`. It **fails closed with 503** if the secret is unset. It handles `user.created`, `user.updated` and `user.deleted` through `UserService.SyncUser` and `DeleteUser`; delete runs the account cascade (`accountService` plus each `DataCleaner`).

### 5.3 Authorization model (`internal/authz`)

All authorization is in code; there is no roles collection.

| Role (`models.User.Role`) | Meaning |
|---|---|
| `user` | visitor; no admin panel |
| `admin` | panel access, plus any of the assignable `Permissions`: `editor`, `approver`, `attributes` |
| `superuser` | everything. Created only by `go run ./cmd/superuser`, never through the API |

- **Admin surface:** `authz.Has(user, perm)` with `PermAdmin | PermEditor | PermApprover | PermAttributes | PermSuperuser`. It fails closed on a nil user or unknown role.
- **Visitor surface:** `authz.HasFeature(user, feature)` with `FeatureSearch | FeatureAISearch | FeatureListings | FeatureEnquiries` and the "any feature" gate `FeatureAccess` (`""`). Staff hold every feature.
- `authz.Effective(u)` and `EffectiveFeatures(u)` feed `whoami` and the profile so the UI can hide menu items.
- Access edits are CAS'd on `role_updated_at` (`ErrAccessConflict`, 409).

### 5.4 Gate middleware

| Middleware | Failure responses |
|---|---|
| `WithAdminAuthorization(required...)` | 403 `admin access required`; 500 `ErrAdminCheckFailed` if no user is in context (chain-order bug) |
| `WithFeature(f)` | 403 `access_required` (holds no features) or 403 `feature_not_included` + `data.feature`; 500 on chain-order bug |

`WithAdminAuthorization` **is also the audit point** (`middleware/audit.go`). Every mutating admin request (non-GET/HEAD/OPTIONS) writes an `adminActions` row with the email, method, path, status, target user, `X-Admin-Action` id and a SHA-256 of the payload, whatever the outcome, including panics. Denials are written as well, throttled to one per email per minute. Audit writes fail open: an error is logged, and the request is not failed. An admin route cannot opt out of auditing without also losing its authorization check.

Fine-grained checks that depend on the target, not the caller (e.g. "the assignee must hold editor", "superusers are immutable", "you can't delete yourself"), live in the service or handler and return a specific `apperrors` value.

### 5.5 Other edge guards

- `HostGuard`: Host-header allowlist (`values.server.allowedHosts` / `ALLOWED_HOSTS`). Loopback and `/health` always pass.
- CORS: `CORS_ALLOWED_ORIGINS` allowlist. An empty list is permissive. The frontend calls the API server-side through its `/api/proxy`, so it normally needs no entry.
- Rate limiting exists only where anonymous or costly: an in-memory per-IP limiter on `/v1/public/finder/*` and per-user limits on AI search. Other public routes intentionally have no limiter (decision D-018).

---

## 6. Configuration and env vars

There are two layers, loaded by `config.LoadConfigFromEnv` (`internal/config/config.go`):

1. **`values/<ENVIRONMENT>/values.yaml`** holds non-secret tunables, page sizes, external URLs, cron switches and feature flags (`warehousehub.aisearch.enabled`). `ENVIRONMENT` defaults to `integration`. `VALUES_FILE` points at an explicit file. A missing values file is **fatal**.
2. **Env vars** (`.env` via godotenv locally, `/etc/crunch/crunch.env` in prod) hold secrets and per-deploy overrides. They are read **only** in `internal/config`, by `Load<Section>Config()` methods, and override the YAML default.

Rules:

- Never call `os.Getenv` outside `internal/config`. The finder's `FINDER_*` and AI search's `AISEARCH_USER_*` are existing exceptions; don't add more.
- Every env var read must appear in `.env.example` with a comment. `env_example_test.go` enforces this.
- `values/integration` and `values/production` must stay identical apart from an explicit allowlist (`allowedHosts`, `async.workerCount`, `cron.jobs.*.enabled`). `values_drift_test.go` enforces this, so add any new key to **both** files.
- Values structs: one `XValues` struct per block with `yaml:"camelCase"` tags and a doc comment per field, nested under `WarehouseHubValues` for domain services.
- Integer overrides go through `atoiEnv` (malformed values log a warning and fall back), durations through `durationEnv`, lists through `parseCSV`.
- Optional integrations degrade rather than fail. If `GOOGLE_MAPS_API_KEY`, `VOYAGE_API_KEY` or the LLM keys are empty, the provider stays `nil` and the service runs a fallback path. Only `CLERK_SECRET_KEY` and a reachable Mongo are hard requirements.

---

## 7. Response and error format

Every JSON response goes through `middleware.SendJSONResponse` or `middleware.SendJSONError` (`internal/middleware/response.go`):

```json
{ "success": true,  "data": { ... } }
{ "success": false, "error": "human message", "code": "machine_code", "data": { ... } }
```

- `code` and the error `data` are omitted when empty. Clients branch on `code` when two errors share an HTTP status (`version_conflict`, `feature_not_included`, `access_required`, `submit_blocked`, `listing_gone`, `invalid`, …).
- `apperrors.Error{Code, Message, ErrCode, Data}` (`internal/errors/errors.go`, imported as **`apperrors`**) is the only error type that reaches the wire. Shared sentinels live there (`ErrInvalidRequestBody`, `ErrNotFound`, `ErrInternal`, `ErrMethodNotAllowed`, …).
- Status mapping used throughout:

| Service error | HTTP | `code` |
|---|---|---|
| `*ValidationError` (`Invalidf`) | 400 | `invalid` |
| `*SubmitBlockedError` | 400 | `submit_blocked` + `data.problems` |
| not found sentinel | 404 | — |
| `*StateError` (`Conflict(code, …)`) / `ErrStale` | 409 | the state code / `version_conflict` |
| gone (archived listing) | 410 | `listing_gone` |
| anything else | 500 `internal error` | — (real error logged, never returned) |

- Non-JSON exceptions: the CSV export (`text/csv` + `Content-Disposition`), HostGuard and webhook errors (`http.Error` plain text).
- Status codes: 200 for reads and updates. 201 for a create that actually created something (an idempotent replay returns 200 with the existing id).

---

## 8. Validation

There are three layers, applied in this order:

1. **Transport** (middleware): `DeserializeJson[T]` caps the body at 1 MB (413), rejects empty or nil bodies (400) and invalid JSON (400), then **HTML-sanitizes every string field** with bluemonday StrictPolicy, recursing into nested structs, slices and maps. `DeserializeJsonOptional[T]` lets an empty body through. Routes that must decode their own body call `middleware.SanitizeStruct`.
2. **Handler**: only query-string and id parsing (`ObjectIDFromHex`, `strconv.Atoi` with bounds, enum switch on `status`). Problems return `badRequest(w, r, "<field> must be …")`.
3. **Service**: all business validation. Lengths are counted with `utf8.RuneCountInString`, never `len`. Text is unescaped from the sanitizer's entities before validating or storing. Phones go through `utils.NormalizePhone` (E.164, default region IN). Messages name the field and the allowed range.

There is no validation library and no struct-tag validation. Request structs are plain structs with `json` tags.

Where the raw value matters (e.g. the finder's place names, which the sanitizer can mangle), capture the raw body before deserializing (`finder/validate.go`, `captureRawText`), and treat "non-empty raw, empty after cleaning" as an explicit case.

---

## 9. Logging

- One global JSON `slog` logger: `internal/util/log`, with `log.Info/Warn/Error/Debug(msg, "key", value, ...)`. The level is Info, so `Debug` is effectively off.
- Messages are lowercase, short and constant. Data goes in key/value pairs with **snake_case** keys (`"error", err`, `"path", r.URL.Path`, `"clerk_id", id`, `"admin_email", email`).
- In handlers, prefer `middleware.GetLogger(r)` (request-scoped when `WithLogger()` is chained; falls back to the global logger otherwise).
- `WithLogEnabled()` (outermost on every route) logs `incoming request` with method, path and remote address. `WithAdminAuthorization` logs one `admin request` line per admin call.
- Log the real error at the boundary that swallows it (the `default:` branch of `send`), once. Never return internal error text to the client.
- Never log secrets, tokens or full request bodies. The admin audit stores only a payload hash.
- Boot failures: `log.Error(...)` then `os.Exit(1)` in `main`.

---

## 10. Database access patterns

- **One package touches Mongo: `internal/models`.** Services reach it only through their `store.Store` interface. Controllers never import the driver except for `primitive.ObjectID` parsing.
- `models.DB` is a package-level `*mongo.Database` set by `models.Connect` (10 s connect + ping).
- Collection names are snake_case plural, defined only in `models/collections.go` (`users`, `change_log`, `warehouse_revisions`, `search_events`, …). The admin audit collection is `adminActions`, a legacy exception.
- Field names: BSON `snake_case`, JSON `camelCase`. Shared BSON keys (`_id`, `updated_at`, `created_at`, `email`) are constants in `models/fields.go`. Other keys stay literal.
- IDs: `primitive.ObjectID` with `bson:"_id,omitempty" json:"id"`. Ids cross the HTTP boundary as hex strings, and request structs may embed `primitive.ObjectID` directly (it unmarshals from a hex string).
- Timestamps: `CreatedAt` and `UpdatedAt` as `time.Time` in UTC. Optional or lifecycle times (`DeletedAt`, `DeactivatedAt`) are `*time.Time` with `omitempty`.
- Concurrency: optimistic CAS on `updated_at` or `version`, with the client echoing `expectedUpdatedAt`. Append-only arrays use `$push` via `FindOneAndUpdate(... ReturnDocument After)` and don't need CAS.
- Idempotency: a unique compound index (e.g. `user_id + idempotency_key`). Check-then-insert, and treat `ErrDuplicateKey` as "already done". The async layer has its own idempotency store keyed on message id.
- Soft delete and PII: users are deactivated and scrubbed. Each service storing user data exposes `Cleaner() accountService.DataCleaner` (`Name()`, `DeleteUserData(ctx, userID)`) and is registered in `InjectDefaultServices`.
- Pagination: `skip = (page-1)*limit` (`skipFor`) plus a separate count, returned as `page[T]`.
- Auditability: staff writes to domain entities go to `change_log` with full before and after documents (`domain.ChangeEntry`). Admin HTTP mutations go to `adminActions` automatically.

---

## 11. Async jobs and cron

- **Dispatch:** `InternalServices.Dispatcher.Dispatch(ctx, processType, userID, payload)` enqueues onto SQS. Use `DispatchKeyed` for a stable message id (exactly-once with the idempotency gate).
- **Process types** are declared in the owning service's `service.go` as `pipeline.ProcessType` with the format `"<service>.<snake_action>"` (e.g. `"enquiries.x"`, `"catalog.media_gc"`), next to a `XPayload` struct.
- **Handlers** are registered in `internal/services/asyncHandler/registry.go` using `Typed(func(ctx, userID string, p XPayload) error { return svc.X(ctx, p) })`. Add the service to `ServiceLocator` if it isn't there yet. Retries, the DLQ and idempotency are handled by the handler (`values.async`, `values.sqs`).
- **Cron** jobs are defined in `internal/cron/jobs_<area>.go` as `Job{Name, Spec, Resolve, Process, CatchUp}`. A job only resolves units and enqueues them onto the same queue. Every job ships **dark**: add `cron.jobs.<name>` to both values files, enable it in integration first, and turn it on in production only once it has proven itself. Superusers can force-run jobs from the admin panel.

---

## 12. Testing

- Run with `go test ./...`. CI also runs `gofmt -l` (it fails on any unformatted file), `go vet` and `go build`.
- Use stdlib `testing` only, with `t.Fatalf`/`t.Errorf`. Table tests with `t.Run` are common. Don't add assertion or mock libraries.
- **Service unit tests** (`internal/services/<x>/service/service_test.go`) use a hand-written **in-memory `memStore`** that implements `store.Store` with Mongo's semantics (CAS, soft delete, duplicate key), guarded by a mutex and returning cloned copies. Put the fake in `mem_test.go` or `fake_test.go`. Construct the service with `NewService(newMemStore(), &changelog.Memory{}, config.XValues{...}, ...)` and override `now` when time matters.
- **Integration tests** (`integration_test.go`, `TestIntegration*`) run against real Mongo and are **skipped unless `WH_MONGO_TEST_URI` is set**. Each creates a uniquely named DB (`wh_<svc>_it_<nanos>`), calls the relevant `EnsureXIndexes`, and drops the DB in `t.Cleanup`.
  ```
  WH_MONGO_TEST_URI=mongodb://127.0.0.1:27999 go test ./internal/services/enquiryService/... -run Integration
  ```
- Live third-party tests (e.g. `groq_live_test.go`) are skipped unless their API key env var is set.
- **Controller tests** use `httptest` and put the caller and decoded DTO into the context directly (`deserReq(caller, dto)` in `controllers/admin/helpers_test.go`) rather than running real JWT. Mongo calls in controllers go through **package-level function-variable seams** (`var findUserByID = models.FindUserByID`), which tests swap and restore with `t.Cleanup`.
- **Config tests** guard `.env.example` coverage, values drift and HTTP timeout parsing. Keep them green when you add config.
- Name tests `Test<Unit>_<Behaviour>` or `Test<Behaviour>`.

---

## 13. Frontend contract (frontend code is not in this repo)

The frontend repo should document its own design tokens, component library, page/layout patterns, API client and state handling. The backend relies on the following:

- **Same Clerk application** as the backend. Every authenticated call sends `Authorization: Bearer <Clerk session JWT>`.
- **Server-side proxy:** the frontend calls the API through its own `/api/proxy` route, which is why CORS can stay locked down.
- **Envelope:** always unwrap `{success, data}`. On failure, show `error` and branch on `code`.
- **Access UX:**
  - `GET /v1/user/profile` returns `features` (effective).
  - `GET /v1/admin/whoami` returns effective permissions for gating admin menus.
  - Handle 403 `access_required` (no access yet) and `feature_not_included` (`data.feature`) as distinct states.
- **Optimistic concurrency:** admin edit screens must send back the `updatedAt` they read as `expectedUpdatedAt`, and on 409 `version_conflict` refetch and retry.
- **Idempotency:** public creates such as enquiries need a client-generated `idempotencyKey`. A 200 (instead of 201) means it was a replay.
- **Admin audit:** send an `X-Admin-Action` header (≤128 chars) on admin mutations to tie related requests together in the audit log.
- **Text:** the API stores sanitized text. Render it as text, never as HTML.

---

## 14. Rules for a new module

Follow every one of these:

**Layout**
1. Model in `internal/models/<entity>.go`: collection const in `collections.go`, `bson` snake_case / `json` camelCase tags, `Ensure<Entity>Indexes` registered in `cmd/service/app_context.go`, query funcs named `Verb<Entity>[By…]` that return `ErrNotFound` / `ErrDuplicateKey` / `ErrVersionConflict`.
2. Service at `internal/services/<name>Service/` with exactly `service.go` (package doc, interface, `XRequest` / `XResult` / `XPayload` types, `ProcessType` consts), `errors.go`, `store/store.go` (interface + thin forwarder to `models.*`), `service/` (unexported `svc`, `NewService`, `var _ Iface = (*svc)(nil)`), and `dto/` if needed.
3. Controller at `cmd/service/controllers/<name>/{routes.go,handlers.go}` with `Handle(appCtx)` called from `loadAppAPIs`.
4. Wire through a `config.InternalServices` field built in `providers.InjectDefaultServices`. No globals, no `init()` wiring.

**HTTP**
5. Every route uses the standard chain in this order: gate (`WithFeature` / `WithAdminAuthorization`) → `WithJWTAuthentication` (or `WithOptionalJWT`) → `DeserializeJson[T]` (body routes) → `WithMethods` → `With(appCtx.Middleware())` → `AllowCORS()` → `WithLogEnabled()`.
6. Put visitor routes under `/v1/public/`, gated by a **feature**. If you add a new feature, also add it to `authz.Features` and to `ErrInvalidFeatures`. Put staff routes under `/v1/admin/`, gated by `WithAdminAuthorization(<least permission>)`.
7. Use one path per action and `POST` for every mutation. Ids go in `?id=` for GET and the JSON body for POST. Use `http.MethodX` constants, not string literals.
8. Handlers stay thin. Use the package-local `service(r)`, `badRequest`, `actorOf` and `send` helpers, and keep **all** error→HTTP mapping in `send`/`sendErr`.

**Errors and validation**
9. Services return `Invalidf(...)`, `Conflict(code, ...)` or package sentinels. Never return an `apperrors.Error` from a service, and never leak an internal error message to the client (log it in `send`'s default branch and return `ErrInternal`).
10. Validate in the service. Name limits as constants or values-block tunables, count runes rather than bytes, unescape sanitized text before use, and write messages that name the field and its range.

**Data**
11. Staff-editable entities carry `updated_at` CAS (`expectedUpdatedAt` in requests), and every staff write records a `change_log` entry with an `Actor`. Add a `domain.Entity*` constant for the new entity.
12. Anything that stores user data implements `Cleaner()` and is registered in the account-deletion cascade.
13. Public creates are idempotent (a client key plus a unique index).

**Config, async and logging**
14. New tunables go in a typed `XValues` block, added to **both** `values/*/values.yaml`. New env vars are read only in `internal/config` and listed in `.env.example`.
15. Optional external dependencies are `nil`-able and degrade gracefully, with a startup log line saying they were injected or skipped.
16. Async work: a `ProcessType` named `"<service>.<action>"`, a typed payload, and registration in `asyncHandler/registry.go`. Cron jobs ship disabled.
17. Log with `internal/util/log` or `middleware.GetLogger(r)`: lowercase messages, snake_case keys, no secrets.

**Code style**
18. Import the errors package as `apperrors` (some old files use `errors`; don't copy that). Group imports as stdlib, third-party, then `github.com/atharva-ng/crunch/...`.
19. Write a doc comment on every exported identifier and every non-obvious constant. Explain *why*, and cite the decision or spec id (`D-104`, `spec 06`) when one drove the behaviour. Comments are prose sentences, not tag-style notes.
20. Tests: a `memStore` fake for service tests, a `WH_MONGO_TEST_URI`-gated integration test for the store, function-variable seams for controller tests. Stdlib `testing` only, and keep the code `gofmt`-clean.

---

## 15. Known inconsistencies (don't copy these)

- `models/user.go` and `models/db.go` use the `(found bool, *T, error)` return style. WarehouseHub models use `(*T, error)` + `ErrNotFound`, which is the style to follow.
- `middleware/response.go` and `controllers/users` import `internal/errors` as `errors` (shadowing stdlib). Use `apperrors`.
- `controllers/users.HandleUpdateProfile` maps any non-`apperrors` failure to 404 `user not found` instead of 500.
- `healthcheck` passes `"GET"` instead of `http.MethodGet`.
- `adminActions` is the one camelCase collection name, and its constant lives in `models/admin_action.go` instead of `collections.go`.
- The finder package and the AI search rate limiter read env vars outside `internal/config`.
- The README says the LLM is Anthropic only. AI search can also use Groq (`AISEARCH_PROVIDER=groq`).
