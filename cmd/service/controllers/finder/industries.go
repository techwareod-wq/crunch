package finder

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	"github.com/atharva-ng/crunch/internal/middleware"
	"github.com/atharva-ng/crunch/internal/models"
)

// industryOption is one choice for the finder's "What are you storing?" step:
// an industry from the admin-managed industries collection. Listings carry a
// fit verdict per industry key ("pharma:F"), which /match scores.
type industryOption struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// listIndustries reads the industries in admin order (order, then name).
func listIndustries(r *http.Request) ([]industryOption, error) {
	docs, err := models.ListIndustries(r.Context())
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(docs, func(a, b models.Industry) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)))
	})
	out := make([]industryOption, 0, len(docs))
	for _, d := range docs {
		key := strings.ToLower(strings.TrimSpace(d.Key))
		if key == "" {
			continue
		}
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = d.Key
		}
		out = append(out, industryOption{Key: key, Name: name})
	}
	return out, nil
}

// withKnownIndustries keeps only the industries that exist (unknown keys are
// ignored, as before) and records their display names.
func (c criteria) withKnownIndustries(inds []industryOption) criteria {
	names := make(map[string]string, len(inds))
	for _, i := range inds {
		names[i.Key] = i.Name
	}
	kept := make([]string, 0, len(c.Industries))
	for _, k := range c.Industries {
		if _, ok := names[k]; ok {
			kept = append(kept, k)
		}
	}
	c.Industries, c.IndustryNames = kept, names
	return c
}

// HandleIndustries lists the industries the finder offers.
func HandleIndustries(w http.ResponseWriter, r *http.Request) {
	inds, err := listIndustries(r)
	if err != nil {
		internalErr(w, r, "finder: list industries failed", err)
		return
	}
	middleware.SendJSONResponse(w, r, http.StatusOK, map[string][]industryOption{"industries": inds})
}
