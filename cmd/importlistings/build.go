package main

import (
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/text/unicode/norm"

	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// Root fields the import adds to the Warehouse root (owner-approved
// 2026-12-28). Contact details and notes are staff-only (Public false: the
// public API, search and embeddings never read them); available area is
// public like total area.
const (
	fContactPhone  = "contact_phone"
	fContactPerson = "contact_person"
	fContactEmail  = "contact_email"
	fAvailableArea = "available_area"
	fImportNotes   = "import_notes"
)

func newRootFields(after int) []models.AttributeField {
	return []models.AttributeField{
		{Key: fAvailableArea, Name: "Available area", Type: domain.TypeArea, Public: true, Order: after + 1,
			Description: "Floor area free to rent now (total area is the whole building)."},
		{Key: fContactPhone, Name: "Contact phone", Type: domain.TypeText, Order: after + 2,
			Description: "Staff only. Never shown on the website."},
		{Key: fContactPerson, Name: "Contact person", Type: domain.TypeText, Order: after + 3,
			Description: "Staff only. Never shown on the website."},
		{Key: fContactEmail, Name: "Contact email", Type: domain.TypeText, Order: after + 4,
			Description: "Staff only. Never shown on the website."},
		{Key: fImportNotes, Name: "Import notes", Type: domain.TypeLongtext, Order: after + 5,
			Description: "Staff only. Details from the listings sheet the site has no field for (unclear rents, capacity, facilities…)."},
	}
}

// addRootFields returns the root node with the import's fields added
// (validated like the attributes API) and the keys it added. A field that
// already exists must have the same type and visibility.
// heightMinFt (flag) sets the root height field's minimum, in feet (the
// field stores metres). 0 leaves the rule alone.
var heightMinFt float64

// rootChange is what the import does to the Warehouse root node.
type rootChange struct {
	Old, New         models.AttributeNode
	Added            []string
	HeightRule       bool                     // the height minimum was changed
	HeightValsBefore []models.FieldValidation // for undo
}

func (c rootChange) changed() bool { return len(c.Added) > 0 || c.HeightRule }

func addRootFields(snap *domain.Snapshot, nodes []models.AttributeNode, inds []models.Industry) (rootChange, error) {
	ri := slices.IndexFunc(nodes, func(n models.AttributeNode) bool { return n.Key == domain.RootKey })
	if ri < 0 {
		return rootChange{}, fmt.Errorf("the Warehouse root node is missing")
	}
	old := nodes[ri]
	rc := rootChange{Old: old, New: old}
	upd := old.Clone()
	maxOrder := 0
	for _, f := range upd.Fields {
		maxOrder = max(maxOrder, f.Order)
	}
	for _, f := range newRootFields(maxOrder) {
		if cur, ok := upd.Field(f.Key); ok {
			if cur.Type != f.Type || cur.Public != f.Public {
				return rc, fmt.Errorf("root field %s already exists with a different type or visibility: refusing to touch it", f.Key)
			}
			continue
		}
		upd.Fields = append(upd.Fields, f)
		rc.Added = append(rc.Added, f.Key)
	}
	if heightMinFt > 0 {
		h, ok := upd.Field("height")
		if !ok || h.Unit == nil || h.Unit.Family != domain.DimLength {
			return rc, fmt.Errorf("--height-min-ft: the root has no length-type height field")
		}
		want := math.Round(heightMinFt*domain.MPerFt*1e4) / 1e4
		rc.HeightValsBefore = append([]models.FieldValidation{}, h.Validations...)
		vals := []models.FieldValidation{}
		set := false
		for _, v := range h.Validations {
			if v.Kind == "min" {
				if f, ok := domain.DecodeValue[float64](v.Value); ok && f == want {
					set = true // already this rule
					vals = append(vals, v)
					continue
				}
				v = models.FieldValidation{Kind: "min", Value: want, Message: fmt.Sprintf("must be at least %g ft", heightMinFt)}
				rc.HeightRule, set = true, true
			}
			vals = append(vals, v)
		}
		if !set {
			vals = append(vals, models.FieldValidation{Kind: "min", Value: want, Message: fmt.Sprintf("must be at least %g ft", heightMinFt)})
			rc.HeightRule = true
		}
		h.Validations = vals
	}
	if !rc.changed() {
		return rc, nil
	}
	v, err := domain.ValidateNode(domain.NewSnapshot(snap.Version, nodes, inds), upd)
	if err != nil {
		return rc, fmt.Errorf("root node change: %w", err)
	}
	v.ID, v.Version = old.ID, old.Version+1
	rc.New = v
	return rc, nil
}

// Docs written for one row. The import markers (import_batch, import_row)
// let undo find exactly what this import wrote.
type importWarehouse struct {
	models.Warehouse `bson:",inline"`
	ImportBatch      string `bson:"import_batch"`
	ImportRow        int    `bson:"import_row"`
}

type importRevision struct {
	models.WarehouseRevision `bson:",inline"`
	ImportBatch              string `bson:"import_batch"`
}

type importRent struct {
	models.WarehouseRent `bson:",inline"`
	ImportBatch          string `bson:"import_batch"`
}

type importMedia struct {
	models.WarehouseMedia `bson:",inline"`
	ImportBatch           string `bson:"import_batch"`
}

// importRow keeps the whole CSV row (internal columns included) next to
// the listing, in its own staff-only collection that nothing serves.
type importRow struct {
	ID          primitive.ObjectID `bson:"_id"`
	Batch       string             `bson:"batch"`
	Row         int                `bson:"row"`
	WarehouseID primitive.ObjectID `bson:"warehouse_id"`
	Status      string             `bson:"status"`
	NameSource  string             `bson:"name_source"`
	Flags       []string           `bson:"flags"`
	Raw         []cell             `bson:"raw"`
	CreatedAt   time.Time          `bson:"created_at"`
}

type built struct {
	Plan      *planRow
	Warehouse importWarehouse
	Revision  importRevision
	Rent      *importRent
	Media     *importMedia
	Row       importRow
}

// photo is a downloaded image ready for storage (apply only).
type photo struct {
	Key         string
	Filename    string
	ContentType string
	Bytes       []byte
}

func fv(v any) *models.FieldValue { return &models.FieldValue{V: v} }

// attributes builds the raw attribute data for a row; CanonicalizeAttributes
// then validates it exactly as the admin API would.
func (p *planRow) attributes(snap *domain.Snapshot) models.Attributes {
	root := map[string]*models.FieldValue{"name": fv(p.Name)}
	if p.Description != "" {
		root["description"] = fv(p.Description)
	}
	if p.Address != nil {
		root["address"] = fv(*p.Address)
	}
	if p.Location != nil {
		root["location"] = fv(*p.Location)
	}
	if p.TotalArea != nil {
		root["total_area"] = fv(models.Area{Value: p.TotalArea.Value, Unit: p.TotalArea.Unit})
	}
	if p.AvailableArea != nil {
		root[fAvailableArea] = fv(models.Area{Value: p.AvailableArea.Value, Unit: p.AvailableArea.Unit})
	}
	if p.Rent != nil {
		root["rent"] = fv(*p.Rent)
	}
	if p.HeightFt != nil {
		root["height"] = &models.FieldValue{V: *p.HeightFt, Raw: &models.RawValue{Value: *p.HeightFt, Unit: domain.UnitFt}}
	}
	if p.Type != "" {
		root["type"] = fv(p.Type)
	}
	root[fContactPhone] = fv(p.ContactPhone)
	if p.ContactPerson != "" {
		root[fContactPerson] = fv(p.ContactPerson)
	}
	if p.ContactEmail != "" {
		root[fContactEmail] = fv(p.ContactEmail)
	}
	if len(p.Notes) > 0 {
		root[fImportNotes] = fv(strings.Join(p.Notes, "\n"))
	}
	attrs := models.Attributes{domain.RootKey: {Status: domain.StatusYes, Fields: root}}
	// Every other top-level feature is "unknown", never a silent "no": the
	// sheet doesn't say. Cold storage is "yes" only when the category says so.
	for _, k := range snap.Children(domain.RootKey) {
		attrs[k] = models.NodeState{Status: domain.StatusUnknown}
	}
	if p.ColdStorage {
		cs := models.NodeState{Status: domain.StatusYes}
		if p.Temperature != "" {
			cs.Fields = map[string]*models.FieldValue{"temperature": fv(p.Temperature)}
		}
		attrs["coldstorage"] = cs
		for _, k := range snap.Children("coldstorage") {
			attrs[k] = models.NodeState{Status: domain.StatusUnknown}
		}
	}
	return attrs
}

// build turns a planRow into the docs create + approve would have left
// (catalogService Create / buildPublish / finishApprove), using the same
// domain code, so the search projection is exactly what approve writes.
// Hidden rows become an unpublished warehouse with an open draft.
func build(snap *domain.Snapshot, p *planRow, batch string, actor string, ph *photo, now time.Time) (built, error) {
	attrs, err := domain.CanonicalizeAttributes(snap, p.attributes(snap))
	if err != nil {
		return built{}, fmt.Errorf("row %d: %w", p.Row, err)
	}
	content := models.ListingContent{Attributes: attrs, Media: []models.MediaRef{}}
	shortID, err := newShortID()
	if err != nil {
		return built{}, err
	}
	w := models.Warehouse{
		ID: primitive.NewObjectID(), ShortID: shortID, SlugHistory: []string{}, Status: p.Status, RevSeq: 1,
		CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
	}
	out := built{Plan: p}
	if ph != nil {
		mid := primitive.NewObjectID()
		key := fmt.Sprintf("wh/%s/%s/%s", w.ID.Hex(), mid.Hex(), ph.Filename)
		ph.Key = key
		out.Media = &importMedia{WarehouseMedia: models.WarehouseMedia{
			ID: mid, WarehouseID: w.ID, Kind: models.MediaPhoto, Visibility: models.VisibilityPublic,
			Key: key, Filename: ph.Filename, ContentType: ph.ContentType, Bytes: int64(len(ph.Bytes)),
			Status: models.MediaReady, UploadedBy: actor, CreatedAt: now,
		}, ImportBatch: batch}
		content.Media = []models.MediaRef{{MediaID: mid, Order: 1, IsCover: true}}
	}
	w.Name, _ = rootValue[string](attrs, "name")
	addr, hasAddr := rootValue[models.Address](attrs, "address")
	if hasAddr {
		w.City = addr.City
	}
	rev := models.WarehouseRevision{
		ID: primitive.NewObjectID(), WarehouseID: w.ID, Version: 1, Rev: 1, Content: content,
		Review: []models.ReviewEntry{}, CreatedBy: actor, UpdatedBy: actor, CreatedAt: now, UpdatedAt: now,
	}
	if p.Status == models.WarehouseUnpublished {
		w.Projection = models.Projection{Chips: []string{}, Unk: []string{}, Nums: []models.NumFact{}, Fit: []string{}, NeedsInfo: []string{}}
		rev.State, rev.Open = models.RevDraft, true
		w.OpenRevisionID = &rev.ID
	} else {
		res := domain.Evaluate(snap, attrs, now)
		comp, ver := domain.Completeness(snap, attrs, res)
		w.Live, w.LiveVersion = &content, 1
		w.Projection = res.Projection
		w.Completeness, w.VerifiedRatio = round4(comp), round4(ver)
		if hasAddr {
			w.Country, w.PostalCode, w.Locality = addr.Country, addr.PostalCode, addr.Locality
		} else {
			// Every row is in India (owner's instruction). Search only
			// returns listings of the searched country, so a row without a
			// storable address still needs it to be found.
			w.Country = "IN"
		}
		if loc, ok := rootValue[models.Location](attrs, "location"); ok {
			w.Loc = domain.NewGeoPoint(loc.Lat, loc.Lng)
		}
		if a, ok := rootValue[models.Area](attrs, "total_area"); ok {
			w.TotalSqm = a.Sqm
		}
		if rent, ok := rootValue[models.Money](attrs, "rent"); ok {
			if pr, ok := domain.NormalizePrice(rent, w.TotalSqm); ok {
				w.Price = &pr
			}
			out.Rent = &importRent{WarehouseRent: models.WarehouseRent{WarehouseID: w.ID, TermsVersion: 1, Headline: rent, EffectiveFrom: now}, ImportBatch: batch}
		}
		if out.Media != nil {
			w.CoverKey = out.Media.Key
		}
		w.Slug = slugFor(w.Name, w.City, w.ShortID)
		w.SlugHistory = []string{w.Slug}
		w.PublishedAt = &now
		rev.State, rev.ApprovedBy, rev.ApprovedAt = models.RevApproved, actor, &now
		rev.Review = append(rev.Review, models.ReviewEntry{Action: "approve", By: actor, At: now, Comment: "CSV import " + batch})
	}
	out.Warehouse = importWarehouse{Warehouse: w, ImportBatch: batch, ImportRow: p.Row}
	out.Revision = importRevision{WarehouseRevision: rev, ImportBatch: batch}
	out.Row = importRow{ID: primitive.NewObjectID(), Batch: batch, Row: p.Row, WarehouseID: w.ID, Status: p.Status,
		NameSource: p.NameSource, Flags: append([]string{}, p.Flags...), Raw: p.Raw, CreatedAt: now}
	return out, nil
}

func rootValue[T any](a models.Attributes, field string) (T, bool) {
	var zero T
	v := a.Value(domain.RootKey, field)
	if v == nil {
		return zero, false
	}
	return domain.DecodeValue[T](v.V)
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// Short ids and slugs as catalogService/service/slug.go (unexported there).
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
