package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/atharva-ng/crunch/internal/config"
	"github.com/atharva-ng/crunch/internal/services/searchService"
	searchsvc "github.com/atharva-ng/crunch/internal/services/searchService/service"
	"github.com/atharva-ng/crunch/internal/services/searchService/store"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// expectedFile is testdata/expected_*.json: each query as the search API's
// own request body and the seed ids it must return.
type expectedFile struct {
	Profile string          `json:"profile"`
	Queries []expectedQuery `json:"queries"`
}

type expectedQuery struct {
	ID      string               `json:"id"`
	Label   string               `json:"label"`
	Admin   bool                 `json:"admin"`
	Filters domain.SearchFilters `json:"filters"`
	Want    []string             `json:"want"`
}

type verifyResult struct {
	Query    expectedQuery
	Got      []string // seed ids returned (TEST- listings only)
	Others   int64    // non-seed listings that also matched
	Err      error
	Mismatch bool
}

func loadExpected(path string) (expectedFile, error) {
	var e expectedFile
	b, err := os.ReadFile(path)
	if err != nil {
		return e, err
	}
	if err := json.Unmarshal(b, &e); err != nil {
		return e, fmt.Errorf("%s: %w", path, err)
	}
	return e, nil
}

// staticRules serves one snapshot to the search service.
type staticRules struct{ snap *domain.Snapshot }

func (r staticRules) Snapshot() *domain.Snapshot { return r.snap }
func (r staticRules) SnapshotAtLeast(context.Context, int64) (*domain.Snapshot, error) {
	return r.snap, nil
}

// verify runs every expected query through the real search service on the
// connected database (read-only; searches are not logged) and compares the
// TEST- listings it returns with the expected seed ids. Other listings in the
// database may match too; they are counted, not failed.
func verify(ctx context.Context, snap *domain.Snapshot, wh config.WarehouseHubValues, exp expectedFile) []verifyResult {
	svc := searchsvc.NewService(store.NewStore(), staticRules{snap}, nil, wh, config.AWSConfig{})
	limit := wh.Search.PageLimitMax
	if limit <= 0 {
		limit = 50
	}
	var out []verifyResult
	for _, q := range exp.Queries {
		res := verifyResult{Query: q, Got: []string{}}
		for page := 1; ; page++ {
			f := q.Filters
			f.Page, f.Limit = page, limit
			resp, err := svc.Search(ctx, f, searchService.Viewer{Admin: q.Admin, Staff: q.Admin, Quiet: true})
			if err != nil {
				res.Err = err
				break
			}
			for _, card := range resp.Results {
				if !strings.HasPrefix(card.Name, namePrefix) {
					res.Others++
					continue
				}
				id, _, _ := strings.Cut(strings.TrimPrefix(card.Name, namePrefix), " ")
				res.Got = append(res.Got, id)
			}
			if int64(page*limit) >= resp.Total || len(resp.Results) == 0 {
				break
			}
		}
		want := slices.Clone(q.Want)
		slices.Sort(want)
		slices.Sort(res.Got)
		res.Mismatch = res.Err != nil || !slices.Equal(want, res.Got)
		out = append(out, res)
	}
	return out
}

// printVerify reports each query and returns how many failed.
func printVerify(results []verifyResult) int {
	failed := 0
	for _, r := range results {
		status := "PASS"
		if r.Mismatch {
			status = "FAIL"
			failed++
		}
		fmt.Printf("%s %-4s %2d seed (+%d other)  %s\n", status, r.Query.ID, len(r.Got), r.Others, r.Query.Label)
		if r.Err != nil {
			fmt.Printf("       error: %v\n", r.Err)
		} else if r.Mismatch {
			want := slices.Clone(r.Query.Want)
			slices.Sort(want)
			fmt.Printf("       want %v\n       got  %v\n", want, r.Got)
		}
	}
	fmt.Printf("verify: %d/%d queries match\n", len(results)-failed, len(results))
	return failed
}
