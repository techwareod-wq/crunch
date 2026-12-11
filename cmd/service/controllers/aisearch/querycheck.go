package aisearch

import (
	"html"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	apperrors "github.com/atharva-ng/crunch/internal/errors"
	"github.com/atharva-ng/crunch/internal/middleware"
	"github.com/atharva-ng/crunch/internal/services/aiSearchService"
)

// defaultMaxQueryChars is the longest accepted query (runes, after
// whitespace is collapsed). AISEARCH_MAX_QUERY_CHARS overrides it.
const defaultMaxQueryChars = 200

const codeQueryTooLong = "query_too_long"

// queryLength is the query's length as the service sees it: the
// deserializer's HTML escaping undone ("&amp;" is one character), trimmed,
// whitespace collapsed.
func queryLength(q string) int {
	return utf8.RuneCountInString(strings.Join(strings.Fields(html.UnescapeString(q)), " "))
}

// checkQuery rejects an empty or over-long query with 400 before the rate
// limit, so a bad request spends no quota and never reaches the LLM.
// Chain it after (outside) DeserializeJson's handler, before the limiter.
func checkQuery(maxChars int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, ok := r.Context().Value(middleware.DeserializerContextKey).(aiSearchService.Request)
			if !ok {
				middleware.SendJSONError(w, r, apperrors.ErrInvalidRequestBody)
				return
			}
			switch n := queryLength(req.Q); {
			case n == 0:
				middleware.SendJSONError(w, r, &apperrors.Error{Code: http.StatusBadRequest,
					Message: "q is required", ErrCode: "invalid"})
				return
			case n > maxChars:
				middleware.SendJSONError(w, r, &apperrors.Error{Code: http.StatusBadRequest,
					Message: "Your search is too long. Please keep it to " + strconv.Itoa(maxChars) + " characters or fewer.",
					ErrCode: codeQueryTooLong})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
