package main

import (
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"
	"unicode"

	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/text/unicode/norm"

	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// seedWarehouse is a `warehouses` doc plus the seed markers --delete-seed
// matches on (seed: true AND a TEST- name).
type seedWarehouse struct {
	models.Warehouse `bson:",inline"`
	Seed             bool   `bson:"seed"`
	SeedID           string `bson:"seed_id"`
}

// seedRevision is the matching `warehouse_revisions` doc (approved v1 for
// live/archived, an open draft for unpublished), so the admin UI's detail,
// history and edit flows work on seed listings.
type seedRevision struct {
	models.WarehouseRevision `bson:",inline"`
	Seed                     bool `bson:"seed"`
}

// built is everything one row writes.
type built struct {
	Warehouse seedWarehouse
	Revision  seedRevision
	Rent      *models.WarehouseRent
}

// build turns a row into the docs that create + approve would have left
// (catalogService buildPublish / PublishWarehouse), evaluated with the same
// domain code so the search projection is exactly what approve writes.
func build(snap *domain.Snapshot, r row, now time.Time) (built, error) {
	raw, err := r.content(snap)
	if err != nil {
		return built{}, err
	}
	attrs, err := domain.CanonicalizeAttributes(snap, raw.Attributes)
	if err != nil {
		return built{}, fmt.Errorf("%s: %w", r.SeedID, err)
	}
	content := models.ListingContent{Attributes: attrs, Media: []models.MediaRef{}}
	shortID, err := newShortID()
	if err != nil {
		return built{}, err
	}
	w := models.Warehouse{
		ID: primitive.NewObjectID(), ShortID: shortID, SlugHistory: []string{}, Status: r.Status, RevSeq: 1,
		CreatedBy: seedActor, CreatedAt: now, UpdatedAt: now,
	}
	addr, _ := rootValue[models.Address](attrs, "address")
	w.Name, _ = rootValue[string](attrs, "name")
	w.City = addr.City

	rev := models.WarehouseRevision{
		ID: primitive.NewObjectID(), WarehouseID: w.ID, Version: 1, Rev: 1, Content: content,
		Review: []models.ReviewEntry{}, CreatedBy: seedActor, UpdatedBy: seedActor, CreatedAt: now, UpdatedAt: now,
	}
	out := built{}

	if r.Status == models.WarehouseUnpublished {
		// A never-approved draft: nothing hoisted, empty projection (Create).
		w.Projection = models.Projection{Chips: []string{}, Unk: []string{}, Nums: []models.NumFact{}, Fit: []string{}, NeedsInfo: []string{}}
		rev.State, rev.Open = models.RevDraft, true
		w.OpenRevisionID = &rev.ID
	} else {
		if problems := domain.SubmitProblems(snap, attrs); len(problems) > 0 {
			// Seed rows may deliberately miss a required value (needs-info
			// tests); the real submit gate would block them, so say so.
			fmt.Printf("  note: %s would not pass submit: %s\n", r.SeedID, strings.Join(problems, "; "))
		}
		res := domain.Evaluate(snap, attrs, now)
		comp, ver := domain.Completeness(snap, attrs, res)
		w.Live, w.LiveVersion = &content, 1
		w.Projection = res.Projection
		w.Completeness, w.VerifiedRatio = round4(comp), round4(ver)
		w.Country, w.PostalCode, w.Locality = addr.Country, addr.PostalCode, addr.Locality
		if loc, ok := rootValue[models.Location](attrs, "location"); ok {
			w.Loc = domain.NewGeoPoint(loc.Lat, loc.Lng)
		}
		if area, ok := rootValue[models.Area](attrs, "total_area"); ok {
			w.TotalSqm = area.Sqm
		}
		rent, hasRent := rootValue[models.Money](attrs, "rent")
		if hasRent {
			if p, ok := domain.NormalizePrice(rent, w.TotalSqm); ok {
				w.Price = &p
			}
			out.Rent = &models.WarehouseRent{WarehouseID: w.ID, TermsVersion: 1, Headline: rent, EffectiveFrom: now}
		}
		w.Slug = slugFor(w.Name, w.City, w.ShortID)
		w.SlugHistory = []string{w.Slug}
		w.PublishedAt = &now
		rev.State, rev.ApprovedBy, rev.ApprovedAt = models.RevApproved, seedActor, &now
		rev.Review = append(rev.Review, models.ReviewEntry{Action: "approve", By: seedActor, At: now, Comment: "seed"})
		if r.Status == models.WarehouseArchived {
			w.ArchivedAt, w.ArchivedBy = &now, seedActor
		}
	}
	out.Warehouse = seedWarehouse{Warehouse: w, Seed: true, SeedID: r.SeedID}
	out.Revision = seedRevision{WarehouseRevision: rev, Seed: true}
	return out, nil
}

// rootValue reads a canonical Warehouse-root value.
func rootValue[T any](a models.Attributes, field string) (T, bool) {
	var zero T
	fv := a.Value(domain.RootKey, field)
	if fv == nil {
		return zero, false
	}
	return domain.DecodeValue[T](fv.V)
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// Short ids and slugs follow catalogService/service/slug.go (unexported
// there): 8 chars of lowercase base32 without look-alikes, and
// `{name}-{city}-{shortId}`.
const (
	shortIDAlphabet = "23456789abcdefghjkmnpqrstuvwxyz"
	shortIDLen      = 8
	maxSlugPart     = 60
)

func newShortID() (string, error) {
	var b strings.Builder
	n := big.NewInt(int64(len(shortIDAlphabet)))
	for i := 0; i < shortIDLen; i++ {
		x, err := rand.Int(rand.Reader, n)
		if err != nil {
			return "", err
		}
		b.WriteByte(shortIDAlphabet[x.Int64()])
	}
	return b.String(), nil
}

func kebab(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	out := b.String()
	if len(out) > maxSlugPart {
		out = strings.TrimRight(out[:maxSlugPart], "-")
	}
	return out
}

func slugFor(name, city, shortID string) string {
	parts := []string{}
	for _, p := range []string{kebab(name), kebab(city), shortID} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "-")
}
