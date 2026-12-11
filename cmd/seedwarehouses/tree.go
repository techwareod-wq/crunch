package main

import (
	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/warehousehub/domain"
)

// seedActor marks everything this tool writes (updated_by / created_by), so
// --delete-seed only ever touches its own docs.
const seedActor = "seed-script"

// seedTree is the test attribute tree the CSV is written against (the repo
// ships no tree beyond the Warehouse root). It covers every projectable field
// type: range, bool, number, multi, pick and ratio, plus a nested node
// (blast_freezer), a node whose own chip isn't filterable (building) and a
// staff-only node (insurance).
func seedTree() []models.AttributeNode {
	node := func(key, parent, name string, order int, public, filterable bool, row string, fields ...models.AttributeField) models.AttributeNode {
		return models.AttributeNode{Key: key, ParentKey: parent, Name: name, Order: order, Public: public,
			Filterable: filterable, FilterRow: row, Fields: fields, Version: 1, UpdatedBy: seedActor}
	}
	field, opts, unit := seedField, seedOpts, seedUnit
	ratio := field("dock_ratio", "Dock ratio (doors per 10,000 sq ft)", domain.TypeRatio, false, 2)
	ratio.Ratio = &models.RatioSpec{Top: "docks.dock_doors", Bottom: "warehouse.total_area", Per: 10000, BottomUnit: domain.UnitSqft}

	return []models.AttributeNode{
		node("cold_storage", domain.RootKey, "Cold storage", 1, true, true, "Cold chain",
			unit(field("temperature", "Temperature", domain.TypeRange, true, 1), domain.DimTemp, domain.UnitC, domain.UnitF),
			field("humidity_control", "Humidity control", domain.TypeBool, false, 2)),
		node("blast_freezer", "cold_storage", "Blast freezer", 1, true, true, "Cold chain",
			unit(field("capacity_mt", "Capacity", domain.TypeNumber, true, 1), domain.DimMass, domain.UnitMT)),
		node("hazmat", domain.RootKey, "Hazmat storage", 2, true, true, "Hazmat",
			opts(field("classes", "Hazard classes", domain.TypeMulti, true, 1),
				"class_2", "Class 2 (gases)", "class_3", "Class 3 (flammable liquids)", "class_8", "Class 8 (corrosives)")),
		node("docks", domain.RootKey, "Loading docks", 3, true, true, "Loading",
			field("dock_doors", "Dock doors", domain.TypeNumber, true, 1), ratio),
		node("building", domain.RootKey, "Building", 4, true, false, "Building",
			opts(field("construction", "Construction", domain.TypePick, true, 1),
				"peb", "Pre-engineered (PEB)", "rcc", "RCC", "shed", "Shed"),
			unit(field("clear_height", "Clear height", domain.TypeNumber, false, 2), domain.DimLength, domain.UnitM, domain.UnitFt),
			unit(field("floor_load", "Floor load", domain.TypeNumber, false, 3), domain.DimLoad, domain.UnitTPerSqm)),
		node("security", domain.RootKey, "Security", 5, true, true, "Security",
			field("cctv", "CCTV", domain.TypeBool, false, 1),
			field("guards_24x7", "24x7 guards", domain.TypeBool, false, 2)),
		node("insurance", domain.RootKey, "Insurance", 6, false, true, "Insurance",
			field("insured", "Insured", domain.TypeBool, false, 1)),
	}
}

// seedRootFields are extra fields the seed adds to the Warehouse root (which
// the service bootstraps, so they are not part of seedTree). All optional: a
// listing without a value (or with a false bool) just has no chip / num.
func seedRootFields() []models.AttributeField {
	return []models.AttributeField{
		seedOpts(seedField("type", "Warehouse type", domain.TypePick, false, 8),
			"general", "General", "bonded", "Bonded", "ftwz", "FTWZ"),
		seedField("food_grade", "Food grade / HACCP", domain.TypeBool, false, 9),
		seedField("open_yard", "Open yard", domain.TypeBool, false, 10),
		seedField("racked", "Racked storage", domain.TypeBool, false, 11),
		seedField("transport_available", "Transport available", domain.TypeBool, false, 12),
		seedField("fire_noc", "Fire NOC", domain.TypeBool, false, 13),
		seedMin(seedUnit(seedField("hold_capacity_mt", "Hold capacity (MT)", domain.TypeNumber, false, 14), domain.DimMass, domain.UnitMT), 0),
	}
}

func seedUnit(f models.AttributeField, d models.Dimension, input ...string) models.AttributeField {
	f.Unit = &models.UnitSpec{Family: d, Input: input}
	return f
}

// seedMin adds a "min" validation (D-137): a lower value is rejected when a
// listing is saved.
func seedMin(f models.AttributeField, min float64) models.AttributeField {
	f.Validations = append(f.Validations, models.FieldValidation{Kind: domain.ValidMin, Value: min})
	return f
}

func seedField(key, name string, t models.FieldType, required bool, order int) models.AttributeField {
	return models.AttributeField{Key: key, Name: name, Type: t, Required: required, Order: order, Public: true, Filterable: true}
}

func seedOpts(f models.AttributeField, kv ...string) models.AttributeField {
	for i := 0; i+1 < len(kv); i += 2 {
		f.Options = append(f.Options, models.FieldOption{Key: kv[i], Label: kv[i+1], Order: i/2 + 1})
	}
	return f
}

// seedIndustries are the industry-fit rules the expected results assume.
func seedIndustries() []models.Industry {
	cond := func(node, field string, cmp models.Cmp, v any) models.Condition {
		return models.Condition{Node: node, Field: field, Cmp: cmp, Value: v}
	}
	ind := func(key, name string, order int, req, pref []models.Condition) models.Industry {
		return models.Industry{Key: key, Name: name, Order: order, Required: req, Preferred: pref, Version: 1, UpdatedBy: seedActor}
	}
	return []models.Industry{
		ind("pharma", "Pharma", 1,
			[]models.Condition{cond("cold_storage", "", domain.CmpIsYes, nil), cond("cold_storage", "temperature", domain.CmpLte, 8.0)},
			[]models.Condition{cond("cold_storage", "humidity_control", domain.CmpEq, true)}),
		ind("ecommerce", "E-commerce", 2,
			[]models.Condition{cond("docks", "dock_doors", domain.CmpGte, 4.0)},
			[]models.Condition{cond("building", "clear_height", domain.CmpGte, 9.0)}),
		ind("chemicals", "Chemicals", 3,
			[]models.Condition{cond("hazmat", "", domain.CmpIsYes, nil), cond("hazmat", "classes", domain.CmpContains, "class_3")},
			[]models.Condition{}),
	}
}

// seedNodeKeys / seedIndustryKeys list what --delete-seed --with-tree removes.
func seedNodeKeys() []string {
	var out []string
	for _, n := range seedTree() {
		out = append(out, n.Key)
	}
	return out
}

func seedIndustryKeys() []string {
	var out []string
	for _, i := range seedIndustries() {
		out = append(out, i.Key)
	}
	return out
}
