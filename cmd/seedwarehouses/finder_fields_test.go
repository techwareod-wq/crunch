package main

import (
	"strings"
	"testing"

	"github.com/atharva-ng/crunch/cmd/service/controllers/finder"
	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// TestFinderCardFieldsArePublic: the finder's search card shows these
// attributes without checking the tree's public flags at request time, so
// each must be public in the seed tree, on a public node (and public
// ancestors). Fails if one becomes staff-only.
func TestFinderCardFieldsArePublic(t *testing.T) {
	snap := testSnapshot(t)
	nodePublic := func(key string) bool {
		for n, ok := snap.Node(key); ok; n, ok = snap.Node(n.ParentKey) {
			if !n.Public {
				return false
			}
			if n.ParentKey == "" {
				return true
			}
		}
		return false
	}
	for _, path := range finder.PublicCardPaths() {
		nodeKey, fieldKey, isField := strings.Cut(path, ".")
		if !isField {
			if _, ok := snap.Node(nodeKey); !ok || !nodePublic(nodeKey) {
				t.Errorf("finder card shows node chip %q: missing or not public", path)
			}
			continue
		}
		_, f, ok := snap.Field(path)
		switch {
		case !ok:
			t.Errorf("finder card shows %q: no such field in the seed tree", path)
		case !f.Public || !nodePublic(nodeKey):
			t.Errorf("finder card shows %q (%s), which is not public", path, fieldKey)
		}
	}
}

// TestHoldCapacityMin: the seed tree's hold_capacity_mt rejects a negative
// value on save (min 0) and keeps accepting zero and positive values.
func TestHoldCapacityMin(t *testing.T) {
	snap := testSnapshot(t)
	_, f, ok := snap.Field("warehouse.hold_capacity_mt")
	if !ok || len(f.Validations) != 1 || f.Validations[0].Kind != domain.ValidMin {
		t.Fatalf("hold_capacity_mt validations = %+v", f)
	}
	for v, wantErr := range map[float64]bool{-5: true, -0.01: true, 0: false, 300: false} {
		a := models.Attributes{domain.RootKey: {Fields: map[string]*models.FieldValue{"hold_capacity_mt": {V: v}}}}
		if _, err := domain.CanonicalizeAttributes(snap, a); (err != nil) != wantErr {
			t.Errorf("hold_capacity_mt=%v: err=%v, want error=%t", v, err, wantErr)
		}
	}
}
