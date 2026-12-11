package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// namePrefix marks seed listings by name (with seed: true on the doc).
const namePrefix = "TEST-"

// CSV layout. The base columns fill the Warehouse root's system fields.
// Every other column (except test_purpose) is an attribute column named by
// the target tree's keys:
//
//	<node>          yes | unknown | blank (= no)
//	<node>.<field>  the field's value, parsed by its type in the target tree:
//	                bool true/false · number (canonical unit) · range "min..max"
//	                · pick option key · multi "a|b" · text
//	warehouse.<f>   an extra Warehouse-root field (e.g. warehouse.height)
//
// The same CSV format therefore works against any attribute tree; a column
// the tree doesn't know is an error before anything is written.
var baseCols = []string{"seed", "seed_id", "name", "status", "city", "locality", "postal_code", "country",
	"lat", "lng", "area_value", "area_unit", "rent_inr", "rent_basis", "rent_on_request", "description"}

var ignoredCols = map[string]bool{"test_purpose": true}

var statuses = map[string]bool{models.WarehouseLive: true, models.WarehouseArchived: true, models.WarehouseUnpublished: true}

// row is one parsed CSV line: validated base values plus the raw attribute
// cells, turned into content against a snapshot by content().
type row struct {
	SeedID string
	Name   string
	Status string
	root   map[string]*models.FieldValue
	cells  []cell // attribute columns, in CSV order
}

type cell struct{ col, val string }

// readRows parses the seed CSV. Every row must be seed=true and named TEST-…
func readRows(r io.Reader) ([]row, error) {
	cr := csv.NewReader(r)
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	idx := map[string]int{}
	isBase := map[string]bool{}
	for _, c := range baseCols {
		isBase[c] = true
	}
	var attrCols []string
	for i, h := range header {
		h = strings.TrimSpace(h)
		idx[h] = i
		if !isBase[h] && !ignoredCols[h] {
			node, field, hasField := strings.Cut(h, ".")
			if !domain.ValidKey(node) || (hasField && !domain.ValidKey(field)) {
				return nil, fmt.Errorf("column %q is not a <node> or <node>.<field> key", h)
			}
			attrCols = append(attrCols, h)
		}
	}
	for _, need := range baseCols {
		if _, ok := idx[need]; !ok {
			return nil, fmt.Errorf("missing column %q", need)
		}
	}
	var out []row
	seen := map[string]bool{}
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		get := func(col string) string {
			if i, ok := idx[col]; ok && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		r, err := parseRow(get)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		for _, c := range attrCols {
			if v := get(c); v != "" {
				r.cells = append(r.cells, cell{c, v})
			}
		}
		if seen[r.SeedID] {
			return nil, fmt.Errorf("line %d: duplicate seed_id %q", line, r.SeedID)
		}
		seen[r.SeedID] = true
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no rows")
	}
	return out, nil
}

func parseRow(get func(string) string) (row, error) {
	r := row{SeedID: get("seed_id"), Name: get("name"), Status: get("status")}
	if !strings.EqualFold(get("seed"), "true") {
		return r, fmt.Errorf("seed must be true (only seed rows are inserted)")
	}
	if r.SeedID == "" {
		return r, fmt.Errorf("seed_id is required")
	}
	if !strings.HasPrefix(r.Name, namePrefix) {
		return r, fmt.Errorf("%s: name must start with %q", r.SeedID, namePrefix)
	}
	if !statuses[r.Status] {
		return r, fmt.Errorf("%s: status must be live, archived or unpublished", r.SeedID)
	}
	num := func(col string) (float64, error) {
		v, err := strconv.ParseFloat(get(col), 64)
		if err != nil {
			return 0, fmt.Errorf("%s: %s is not a number", r.SeedID, col)
		}
		return v, nil
	}
	lat, err := num("lat")
	if err != nil {
		return r, err
	}
	lng, err := num("lng")
	if err != nil {
		return r, err
	}
	area, err := num("area_value")
	if err != nil {
		return r, err
	}
	rent := models.Money{Currency: "INR", Basis: get("rent_basis"), OnRequest: strings.EqualFold(get("rent_on_request"), "true")}
	if !rent.OnRequest {
		inr, err := num("rent_inr")
		if err != nil {
			return r, err
		}
		rent.Amount = int64(math.Round(inr * 100)) // minor units (paise)
	}
	r.root = map[string]*models.FieldValue{
		"name": {V: r.Name},
		"address": {V: models.Address{Line1: "Plot " + r.SeedID + ", " + get("locality"), Locality: get("locality"),
			City: get("city"), PostalCode: get("postal_code"), Country: get("country")}},
		"location":   {V: models.Location{Lat: lat, Lng: lng, Source: domain.LocationManual}},
		"total_area": {V: models.Area{Value: area, Unit: get("area_unit")}},
		"rent":       {V: rent},
	}
	if d := get("description"); d != "" {
		r.root["description"] = &models.FieldValue{V: d}
	}
	return r, nil
}

// content builds the row's attribute data against snap (the target's tree).
func (r row) content(snap *domain.Snapshot) (models.ListingContent, error) {
	root := make(map[string]*models.FieldValue, len(r.root))
	for k, v := range r.root {
		root[k] = v
	}
	attrs := models.Attributes{}
	fields := map[string]map[string]*models.FieldValue{}
	for _, c := range r.cells {
		nodeKey, fieldKey, isField := strings.Cut(c.col, ".")
		n, ok := snap.Node(nodeKey)
		if !ok {
			return models.ListingContent{}, fmt.Errorf("%s: column %q: node %q is not in this database's attribute tree (the bundled test tree needs --with-tree)", r.SeedID, c.col, nodeKey)
		}
		if !isField {
			if nodeKey == domain.RootKey {
				return models.ListingContent{}, fmt.Errorf("%s: the %s root is always yes", r.SeedID, domain.RootKey)
			}
			switch st := strings.ToLower(c.val); st {
			case "no":
			case "yes":
				attrs[nodeKey] = models.NodeState{Status: domain.StatusYes}
			case "unknown":
				attrs[nodeKey] = models.NodeState{Status: domain.StatusUnknown}
			default:
				return models.ListingContent{}, fmt.Errorf("%s: %s must be yes, unknown or blank", r.SeedID, c.col)
			}
			continue
		}
		f, ok := n.Field(fieldKey)
		if !ok {
			return models.ListingContent{}, fmt.Errorf("%s: column %q: field %q is not in this database's attribute tree", r.SeedID, c.col, fieldKey)
		}
		fv, err := cellValue(f, c.val)
		if err != nil {
			return models.ListingContent{}, fmt.Errorf("%s: %s: %w", r.SeedID, c.col, err)
		}
		if nodeKey == domain.RootKey {
			if _, base := root[fieldKey]; base {
				return models.ListingContent{}, fmt.Errorf("%s: %s comes from the base columns", r.SeedID, c.col)
			}
			root[fieldKey] = fv
			continue
		}
		if fields[nodeKey] == nil {
			fields[nodeKey] = map[string]*models.FieldValue{}
		}
		fields[nodeKey][fieldKey] = fv
	}
	for nodeKey, fs := range fields {
		st, ok := attrs[nodeKey]
		if !ok || st.Status != domain.StatusYes {
			return models.ListingContent{}, fmt.Errorf("%s: values given for %s but the node isn't yes", r.SeedID, nodeKey)
		}
		st.Fields = fs
		attrs[nodeKey] = st
	}
	attrs[domain.RootKey] = models.NodeState{Status: domain.StatusYes, Fields: root}
	return models.ListingContent{Attributes: attrs, Media: []models.MediaRef{}}, nil
}

// cellValue reads one attribute cell by the field's type. Numbers and ranges
// are in the field's canonical unit.
func cellValue(f *models.AttributeField, v string) (*models.FieldValue, error) {
	switch f.Type {
	case domain.TypeBool:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("%q is not true/false", v)
		}
		return &models.FieldValue{V: b}, nil
	case domain.TypeNumber:
		x, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", v)
		}
		return &models.FieldValue{V: x}, nil
	case domain.TypeRange:
		lo, hi, ok := strings.Cut(v, "..")
		a, err1 := strconv.ParseFloat(strings.TrimSpace(lo), 64)
		b, err2 := strconv.ParseFloat(strings.TrimSpace(hi), 64)
		if !ok || err1 != nil || err2 != nil {
			return nil, fmt.Errorf("%q is not a min..max range", v)
		}
		return &models.FieldValue{V: models.Range{Min: a, Max: b}}, nil
	case domain.TypePick, domain.TypeText, domain.TypeLongtext:
		return &models.FieldValue{V: v}, nil
	case domain.TypeMulti:
		return &models.FieldValue{V: strings.Split(v, "|")}, nil
	}
	return nil, fmt.Errorf("a %s field can't be set from the CSV", f.Type)
}
