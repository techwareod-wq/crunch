package finder

import (
	"slices"
	"testing"
)

func TestWithKnownIndustries(t *testing.T) {
	q := criteria{Industries: []string{"fmcg", "nope", "pharma"}}
	q = q.withKnownIndustries([]industryOption{{Key: "pharma", Name: "Pharma"}, {Key: "fmcg", Name: "FMCG"}})
	if !slices.Equal(q.Industries, []string{"fmcg", "pharma"}) {
		t.Errorf("industries = %v, want [fmcg pharma] (unknown dropped, order kept)", q.Industries)
	}
	if q.industryName("fmcg") != "FMCG" || q.industryName("other") != "other" {
		t.Errorf("names: fmcg=%q other=%q", q.industryName("fmcg"), q.industryName("other"))
	}
}
