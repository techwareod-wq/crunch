#!/usr/bin/env node
/**
 * generateDataset.js — v3 (cluster-based, realistic hard constraints)
 * -------------------------------------------------------------------
 * Generates ~300 warehouse listings as a CSV compatible with
 *   go run ./cmd/seedwarehouses --with-tree --csv scripts/demo_listings.csv
 *
 * Schema sourced from:
 *   cmd/seedwarehouses/tree.go       → attribute nodes + root fields
 *   cmd/seedwarehouses/rows.go       → CSV column layout (baseCols + attrCols)
 *   cmd/service/controllers/finder/  → near_port/airport/rail computed from lat/lng
 *                                      at RUNTIME (nearPortKm=75, nearAirportKm=50, nearRailKm=25)
 *   internal/warehousehub/domain/    → field types, units, node states
 *
 * Usage:
 *   node scripts/generateDataset.js --dry-run       # validation report, no file
 *   node scripts/generateDataset.js                 # write scripts/demo_listings.csv
 *   node scripts/generateDataset.js --out /p/f.csv  # custom path
 */

'use strict';

const fs = require('fs');
const path = require('path');

// ─── CLI ─────────────────────────────────────────────────────────────────────
const args = process.argv.slice(2);
const DRY_RUN = args.includes('--dry-run');
const outIdx = args.indexOf('--out');
const OUT_FILE = outIdx !== -1 ? args[outIdx + 1]
  : path.join(__dirname, 'demo_listings.csv');

// ─── Hub tables (from finder/hubs.go) ────────────────────────────────────────
// near_port/near_airport/near_rail are COMPUTED at runtime from lat/lng, NOT
// stored in the CSV. The same haversine + thresholds as hubs.go apply.
const NEAR_PORT_KM = 75;
const NEAR_AIRPORT_KM = 50;
const NEAR_RAIL_KM = 25;
const EARTH_KM = 6371.0;

const PORTS = [
  { name: 'JNPT Nhava Sheva', lat: 18.95, lng: 72.95 },
  { name: 'Mumbai Port', lat: 18.94, lng: 72.84 },
  { name: 'Mundra', lat: 22.74, lng: 69.70 },
  { name: 'Kandla', lat: 23.03, lng: 70.22 },
  { name: 'Pipavav', lat: 20.91, lng: 71.51 },
  { name: 'Hazira', lat: 21.10, lng: 72.65 },
  { name: 'Dahej', lat: 21.70, lng: 72.55 },
  { name: 'Kochi', lat: 9.97, lng: 76.26 },
  { name: 'Tuticorin', lat: 8.76, lng: 78.19 },
  { name: 'Chennai', lat: 13.10, lng: 80.30 },
  { name: 'Kamarajar Ennore', lat: 13.25, lng: 80.33 },
  { name: 'Visakhapatnam', lat: 17.69, lng: 83.29 },
  { name: 'Haldia', lat: 22.03, lng: 88.07 },
  { name: 'Paradip', lat: 20.26, lng: 86.67 },
];
const AIRPORTS = [
  { name: 'Mumbai CSMIA', lat: 19.09, lng: 72.87 },
  { name: 'Delhi IGI', lat: 28.56, lng: 77.10 },
  { name: 'Bengaluru Kempegowda', lat: 13.20, lng: 77.71 },
  { name: 'Chennai', lat: 12.99, lng: 80.17 },
  { name: 'Hyderabad Rajiv Gandhi', lat: 17.24, lng: 78.43 },
  { name: 'Kolkata', lat: 22.65, lng: 88.45 },
  { name: 'Pune', lat: 18.58, lng: 73.92 },
  { name: 'Ahmedabad', lat: 23.08, lng: 72.63 },
  { name: 'Kochi', lat: 10.15, lng: 76.40 },
];
const RAIL = [
  { name: 'Tughlakabad Delhi', lat: 28.50, lng: 77.28 },
  { name: 'Dadri', lat: 28.58, lng: 77.57 },
  { name: 'Garhi Harsaru', lat: 28.43, lng: 77.00 },
  { name: 'Khodiyar Ahmedabad', lat: 23.05, lng: 72.50 },
  { name: 'Whitefield Bengaluru', lat: 12.98, lng: 77.75 },
  { name: 'Sanathnagar Hyderabad', lat: 17.46, lng: 78.43 },
  { name: 'Tondiarpet Chennai', lat: 13.13, lng: 80.29 },
  { name: 'Dankuni Kolkata', lat: 22.68, lng: 88.29 },
];

function haversineKm(lat1, lng1, lat2, lng2) {
  const rad = Math.PI / 180;
  const dLat = (lat2 - lat1) * rad;
  const dLng = (lng2 - lng1) * rad;
  const a = Math.sin(dLat / 2) ** 2
    + Math.cos(lat1 * rad) * Math.cos(lat2 * rad) * Math.sin(dLng / 2) ** 2;
  return 2 * EARTH_KM * Math.asin(Math.min(1, Math.sqrt(a)));
}

function nearAny(lat, lng, hubs, km) {
  return hubs.some(h => haversineKm(lat, lng, h.lat, h.lng) <= km);
}

function hubFlags(lat, lng) {
  return {
    nearPort: nearAny(lat, lng, PORTS, NEAR_PORT_KM),
    nearAirport: nearAny(lat, lng, AIRPORTS, NEAR_AIRPORT_KM),
    nearRail: nearAny(lat, lng, RAIL, NEAR_RAIL_KM),
  };
}

// ─── CLUSTERS lookup table ────────────────────────────────────────────────────
// Each cluster carries the data needed to enforce ALL realism rules.
// nearPort/nearAirport/nearRail are pre-computed from lat/lng using the same
// thresholds as the finder, so they don't need to be in the CSV.

const CLUSTERS = [
  // ── Mumbai region ──────────────────────────────────────────────────────────
  {
    id: 'bhiwandi',
    locality: 'Bhiwandi', city: 'Mumbai', state: 'Maharashtra',
    postal: '421302', lat: 19.296, lng: 73.063,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [20, 32],
    region: 'mumbai',
    nameWords: ['Bhiwandi', 'Logistics', 'Eastern'],
  },
  {
    id: 'taloja',
    locality: 'Taloja, Navi Mumbai', city: 'Mumbai', state: 'Maharashtra',
    postal: '410208', lat: 19.060, lng: 73.120,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: true,            // industrial zone
    rateRangeSqft: [22, 35],
    region: 'mumbai',
    nameWords: ['Taloja', 'Industrial', 'Chemical'],
  },
  {
    id: 'panvel',
    locality: 'Panvel', city: 'Mumbai', state: 'Maharashtra',
    postal: '410206', lat: 18.994, lng: 73.110,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [20, 30],
    region: 'mumbai',
    nameWords: ['Panvel', 'Gateway', 'South'],
  },
  {
    id: 'nhava_sheva',
    locality: 'Uran, Nhava Sheva', city: 'Mumbai', state: 'Maharashtra',
    postal: '400702', lat: 18.878, lng: 72.941,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: true,
    rateRangeSqft: [24, 38],
    region: 'mumbai',
    nameWords: ['JNPT', 'Port', 'Nhava'],
  },
  {
    id: 'vasai',
    locality: 'Vasai', city: 'Mumbai', state: 'Maharashtra',
    postal: '401209', lat: 19.470, lng: 72.800,
    allowedTypes: ['general'],
    dgAllowed: false,
    rateRangeSqft: [18, 28],
    region: 'mumbai',
    nameWords: ['Vasai', 'Western', 'North'],
  },
  {
    id: 'navi_mumbai',
    locality: 'Mahape, Navi Mumbai', city: 'Mumbai', state: 'Maharashtra',
    postal: '400710', lat: 19.120, lng: 73.030,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [24, 38],
    region: 'mumbai',
    nameWords: ['Navi Mumbai', 'Mahape', 'Central'],
  },

  // ── Gujarat ────────────────────────────────────────────────────────────────
  {
    id: 'mundra',
    locality: 'Mundra Port', city: 'Mundra', state: 'Gujarat',
    postal: '370421', lat: 22.839, lng: 69.722,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: true,
    rateRangeSqft: [14, 22],
    region: 'gujarat',
    nameWords: ['Mundra', 'Port', 'SEZ'],
  },
  {
    id: 'kandla',
    locality: 'Kandla', city: 'Mundra', state: 'Gujarat',
    postal: '370210', lat: 23.030, lng: 70.220,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: false,
    rateRangeSqft: [13, 20],
    region: 'gujarat',
    nameWords: ['Kandla', 'Deendayal', 'Free Trade'],
  },
  {
    id: 'dahej',
    locality: 'Dahej', city: 'Bharuch', state: 'Gujarat',
    postal: '392130', lat: 21.720, lng: 72.540,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: true,            // chemical/petrochemical SEZ
    rateRangeSqft: [14, 22],
    region: 'gujarat',
    nameWords: ['Dahej', 'Petrochemical', 'Chemical'],
  },
  {
    id: 'surat_sachin',
    locality: 'Sachin GIDC', city: 'Surat', state: 'Gujarat',
    postal: '394230', lat: 21.090, lng: 72.870,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [14, 22],
    region: 'gujarat',
    nameWords: ['Sachin', 'Surat', 'South Gujarat'],
  },
  {
    id: 'surat_hazira',
    locality: 'Hazira', city: 'Surat', state: 'Gujarat',
    postal: '394270', lat: 21.110, lng: 72.630,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: true,            // LNG terminal / industrial
    rateRangeSqft: [14, 20],
    region: 'gujarat',
    nameWords: ['Hazira', 'Industrial', 'Marine'],
  },
  {
    id: 'ahmedabad_changodar',
    locality: 'Changodar', city: 'Ahmedabad', state: 'Gujarat',
    postal: '382213', lat: 22.927, lng: 72.443,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [14, 22],
    region: 'gujarat',
    nameWords: ['Changodar', 'Ahmedabad', 'Sarkhej'],
  },
  {
    id: 'ahmedabad_sanand',
    locality: 'Sanand', city: 'Ahmedabad', state: 'Gujarat',
    postal: '382110', lat: 22.990, lng: 72.380,
    allowedTypes: ['general'],
    dgAllowed: false,
    rateRangeSqft: [14, 20],
    region: 'gujarat',
    nameWords: ['Sanand', 'Industrial', 'Auto'],
  },

  // ── Chennai ────────────────────────────────────────────────────────────────
  {
    id: 'sriperumbudur',
    locality: 'Sriperumbudur', city: 'Chennai', state: 'Tamil Nadu',
    postal: '602105', lat: 12.968, lng: 79.942,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [18, 28],
    region: 'chennai',
    nameWords: ['Sriperumbudur', 'SriCity', 'Western'],
  },
  {
    id: 'oragadam',
    locality: 'Oragadam', city: 'Chennai', state: 'Tamil Nadu',
    postal: '602105', lat: 12.840, lng: 79.950,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [18, 26],
    region: 'chennai',
    nameWords: ['Oragadam', 'Southern', 'Industrial'],
  },
  {
    id: 'ennore',
    locality: 'Ennore', city: 'Chennai', state: 'Tamil Nadu',
    postal: '600057', lat: 13.220, lng: 80.320,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: true,
    rateRangeSqft: [20, 30],
    region: 'chennai',
    nameWords: ['Ennore', 'Kamarajar', 'Port'],
  },
  {
    id: 'ponneri',
    locality: 'Ponneri', city: 'Chennai', state: 'Tamil Nadu',
    postal: '601204', lat: 13.320, lng: 80.190,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: false,
    rateRangeSqft: [18, 26],
    region: 'chennai',
    nameWords: ['Ponneri', 'North Chennai', 'Corridor'],
  },

  // ── Bengaluru ──────────────────────────────────────────────────────────────
  {
    id: 'hoskote',
    locality: 'Hoskote', city: 'Bengaluru', state: 'Karnataka',
    postal: '562114', lat: 13.070, lng: 77.798,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [18, 28],
    region: 'bengaluru',
    nameWords: ['Hoskote', 'Eastern', 'Highway'],
  },
  {
    id: 'nelamangala',
    locality: 'Nelamangala', city: 'Bengaluru', state: 'Karnataka',
    postal: '562123', lat: 13.097, lng: 77.393,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [18, 26],
    region: 'bengaluru',
    nameWords: ['Nelamangala', 'Western', 'NH48'],
  },
  {
    id: 'hosur',
    locality: 'Hosur', city: 'Bengaluru', state: 'Tamil Nadu',
    postal: '635109', lat: 12.740, lng: 77.830,
    allowedTypes: ['general'],
    dgAllowed: false,
    rateRangeSqft: [16, 24],
    region: 'bengaluru',
    nameWords: ['Hosur', 'Industrial', 'Sipcot'],
  },

  // ── Delhi NCR ──────────────────────────────────────────────────────────────
  {
    id: 'manesar',
    locality: 'Manesar', city: 'Delhi NCR', state: 'Haryana',
    postal: '122051', lat: 28.360, lng: 76.940,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: true,            // IMT Manesar industrial
    rateRangeSqft: [20, 32],
    region: 'ncr',
    nameWords: ['Manesar', 'IMT', 'Industrial'],
  },
  {
    id: 'bilaspur_gurugram',
    locality: 'Bilaspur, Gurugram', city: 'Delhi NCR', state: 'Haryana',
    postal: '122413', lat: 28.330, lng: 76.860,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [20, 30],
    region: 'ncr',
    nameWords: ['Bilaspur', 'Gurugram', 'NH48'],
  },
  {
    id: 'tughlakabad',
    locality: 'Tughlakabad ICD', city: 'Delhi NCR', state: 'Delhi',
    postal: '110044', lat: 28.520, lng: 77.280,
    allowedTypes: ['general', 'bonded'],  // ICD → bonded valid
    dgAllowed: false,
    rateRangeSqft: [24, 36],
    region: 'ncr',
    nameWords: ['Tughlakabad', 'ICD', 'South Delhi'],
  },
  {
    id: 'greater_noida',
    locality: 'Greater Noida', city: 'Delhi NCR', state: 'Uttar Pradesh',
    postal: '201306', lat: 28.470, lng: 77.540,
    allowedTypes: ['general'],
    dgAllowed: false,
    rateRangeSqft: [18, 28],
    region: 'ncr',
    nameWords: ['Noida', 'Greater Noida', 'Yamuna'],
  },

  // ── Kolkata ────────────────────────────────────────────────────────────────
  {
    id: 'dankuni',
    locality: 'Dankuni', city: 'Kolkata', state: 'West Bengal',
    postal: '712311', lat: 22.680, lng: 88.290,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [14, 20],
    region: 'kolkata',
    nameWords: ['Dankuni', 'West Bengal', 'Industrial'],
  },
  {
    id: 'haldia',
    locality: 'Haldia', city: 'Kolkata', state: 'West Bengal',
    postal: '721657', lat: 22.030, lng: 88.070,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: true,            // petrochemical / port zone
    rateRangeSqft: [14, 22],
    region: 'kolkata',
    nameWords: ['Haldia', 'Port', 'Petrochemical'],
  },

  // ── Other major locations ──────────────────────────────────────────────────
  {
    id: 'vizag',
    locality: 'Visakhapatnam', city: 'Visakhapatnam', state: 'Andhra Pradesh',
    postal: '530035', lat: 17.680, lng: 83.220,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: false,
    rateRangeSqft: [14, 22],
    region: 'other',
    nameWords: ['Vizag', 'Port', 'Andhra'],
  },
  {
    id: 'kochi',
    locality: 'Kalamassery', city: 'Kochi', state: 'Kerala',
    postal: '683104', lat: 10.050, lng: 76.320,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: false,
    rateRangeSqft: [16, 26],
    region: 'other',
    nameWords: ['Kochi', 'Kerala', 'South'],
  },
  {
    id: 'tuticorin',
    locality: 'Tuticorin', city: 'Tuticorin', state: 'Tamil Nadu',
    postal: '628001', lat: 8.800, lng: 78.140,
    allowedTypes: ['general', 'bonded', 'ftwz'],
    dgAllowed: false,
    rateRangeSqft: [12, 20],
    region: 'other',
    nameWords: ['Tuticorin', 'V.O.Chidambaranar', 'South Port'],
  },
  {
    id: 'pune_chakan',
    locality: 'Chakan', city: 'Pune', state: 'Maharashtra',
    postal: '410501', lat: 18.760, lng: 73.860,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [20, 32],
    region: 'other',
    nameWords: ['Chakan', 'Pune', 'Auto Corridor'],
  },
  {
    id: 'hyderabad_shamshabad',
    locality: 'Shamshabad', city: 'Hyderabad', state: 'Telangana',
    postal: '501218', lat: 17.250, lng: 78.430,
    allowedTypes: ['general', 'bonded'],
    dgAllowed: false,
    rateRangeSqft: [16, 26],
    region: 'other',
    nameWords: ['Shamshabad', 'Hyderabad', 'Airport Zone'],
  },
];

// ─── Pre-compute hub flags for each cluster ───────────────────────────────────
for (const c of CLUSTERS) {
  Object.assign(c, hubFlags(c.lat, c.lng));
}

// ─── Validate FTWZ clusters have nearPort (a sanity check on our data) ────────
for (const c of CLUSTERS) {
  if (c.allowedTypes.includes('ftwz') && !c.nearPort) {
    throw new Error(`Cluster ${c.id} allows FTWZ but nearPort=false — fix lat/lng`);
  }
}

// ─── Discrete filter values (from tree.go) ────────────────────────────────────
const FILTER_DIMS = {
  'warehouse.type': ['general', 'bonded', 'ftwz'],
  'warehouse.food_grade': ['true', 'false'],
  'warehouse.open_yard': ['true', 'false'],
  'warehouse.racked': ['true', 'false'],
  'warehouse.transport_available': ['true', 'false'],
  'warehouse.fire_noc': ['true', 'false'],
  'cold_storage': ['yes', 'no'],
  'blast_freezer': ['yes', 'no'],
  'hazmat': ['yes', 'no'],
  'docks': ['yes', 'no'],
  'building.construction': ['peb', 'rcc', 'shed'],
  'security': ['yes', 'no'],
  'hazmat.classes:class_2': ['present', 'absent'],
  'hazmat.classes:class_3': ['present', 'absent'],
  'hazmat.classes:class_8': ['present', 'absent'],
};

// ─── Impossible / invalid pairs ───────────────────────────────────────────────
// These never appear in the data (physically or by rule).
function pairKey(d1, v1, d2, v2) { return `${d1}=${v1}||${d2}=${v2}`; }

const INVALID_PAIRS = new Set([
  // structural
  pairKey('cold_storage', 'no', 'blast_freezer', 'yes'),
  pairKey('blast_freezer', 'yes', 'cold_storage', 'no'),
  pairKey('hazmat', 'no', 'hazmat.classes:class_2', 'present'),
  pairKey('hazmat', 'no', 'hazmat.classes:class_3', 'present'),
  pairKey('hazmat', 'no', 'hazmat.classes:class_8', 'present'),
  pairKey('hazmat.classes:class_2', 'present', 'hazmat', 'no'),
  pairKey('hazmat.classes:class_3', 'present', 'hazmat', 'no'),
  pairKey('hazmat.classes:class_8', 'present', 'hazmat', 'no'),
  // Rule 7: DG (hazmat=yes) requires fire_noc=true
  pairKey('hazmat', 'yes', 'warehouse.fire_noc', 'false'),
  pairKey('warehouse.fire_noc', 'false', 'hazmat', 'yes'),
  pairKey('hazmat.classes:class_2', 'present', 'warehouse.fire_noc', 'false'),
  pairKey('warehouse.fire_noc', 'false', 'hazmat.classes:class_2', 'present'),
  pairKey('hazmat.classes:class_3', 'present', 'warehouse.fire_noc', 'false'),
  pairKey('warehouse.fire_noc', 'false', 'hazmat.classes:class_3', 'present'),
  pairKey('hazmat.classes:class_8', 'present', 'warehouse.fire_noc', 'false'),
  pairKey('warehouse.fire_noc', 'false', 'hazmat.classes:class_8', 'present'),
  // Rule 8: racked requires height >= 9 m; building.construction=shed is
  // almost never racked (ceiling too low). We model shed+racked as invalid.
  pairKey('warehouse.racked', 'true', 'building.construction', 'shed'),
  pairKey('building.construction', 'shed', 'warehouse.racked', 'true'),
]);

// ─── Deterministic PRNG (xmur3 + mulberry32) ─────────────────────────────────
function seededRng(seed) {
  let h = seed ^ 0xdeadbeef;
  h = Math.imul(h ^ h >>> 16, 0x45d9f3b);
  h = Math.imul(h ^ h >>> 16, 0x45d9f3b);
  h ^= h >>> 16;
  return function rand() {
    h = Math.imul(h ^ h >>> 15, 0x1 | h);
    h ^= h + Math.imul(h ^ h >>> 7, 61 | h);
    return ((h ^ h >>> 14) >>> 0) / 4294967296;
  };
}

// Global RNG seeded for reproducibility
const rng = seededRng(42);

function ri(min, max) { return Math.floor(rng() * (max - min + 1)) + min; }
function rb(p = 0.5) { return rng() < p; }     // random bool with probability p
function pick(arr) { return arr[Math.floor(rng() * arr.length)]; }
function f4(x) { return parseFloat(x.toFixed(4)).toString(); }

// Small lat/lng jitter per listing (keeps all within the cluster)
function jitter(base, spread) { return parseFloat((base + (rng() - 0.5) * spread).toFixed(5)); }

// ─── Name generation ──────────────────────────────────────────────────────────
const NAME_PREFIXES = [
  'Shree', 'Sri', 'Jai', 'National', 'Indo', 'Western', 'Eastern',
  'Southern', 'Northern', 'Premier', 'Modern', 'Horizon', 'Royal', 'Pioneer',
  'Summit', 'Global', 'Continental', 'Apex', 'Prime', 'Standard',
];
const NAME_MIDDLES = [
  'Logistics', 'Freight', 'Storage', 'Cargo', 'Distribution',
  'Trade', 'Industrial', 'Supply Chain', 'Warehousing', 'Commerce',
];
const NAME_SUFFIXES = [
  'Park', 'Hub', 'Centre', 'Solutions', 'Zone', 'Complex', 'Facility',
  'Plaza', 'Terminal', 'Gateway',
];

function warehouseName(cluster, type) {
  const extra = pick(cluster.nameWords);
  const style = ri(0, 2);
  if (style === 0) return `${pick(NAME_PREFIXES)} ${pick(NAME_MIDDLES)} ${NAME_SUFFIXES[ri(0, NAME_SUFFIXES.length - 1)]}`;
  if (style === 1) return `${extra} ${pick(NAME_MIDDLES)} ${NAME_SUFFIXES[ri(0, NAME_SUFFIXES.length - 1)]}`;
  return `${pick(NAME_PREFIXES)} ${extra} ${pick(NAME_MIDDLES)}`;
}

// ─── Core listing builder ─────────────────────────────────────────────────────
const SQM_PER_SQFT = 0.09290304;
const SQFT_PER_SQM = 10.764;

/**
 * Build one listing spec from a cluster + a forced type + optional overrides.
 * Returns a plain object with all CSV fields.
 */
function buildListing(id, cluster, type, overrides = {}) {
  const rng_local = seededRng(id * 97 + 11);  // per-listing seed
  const rl = (...a) => a[Math.floor(rng_local() * a.length)];
  const ri2 = (min, max) => Math.floor(rng_local() * (max - min + 1)) + min;
  const rb2 = (p = 0.5) => rng_local() < p;

  // ── Size ────────────────────────────────────────────────────────────────────
  let areaSqft;
  if (type === 'ftwz') {
    areaSqft = ri2(20000, 800000);
  } else {
    areaSqft = ri2(5000, 500000);
  }
  // Cold storage listings are smaller (rule 5)
  if (overrides.coldStorage === 'yes') {
    areaSqft = ri2(2000, 40000);
  }
  const areaSqm = areaSqft * SQM_PER_SQFT;

  // ── Construction & height ───────────────────────────────────────────────────
  let construction = overrides.construction || (overrides.racked ? rl('peb', 'rcc') : rl('peb', 'rcc', 'shed'));
  // shed construction cannot be racked (rule 8)
  const racked = construction === 'shed' ? false : (overrides.racked !== undefined ? overrides.racked : rb2(0.3));
  const heightMin = racked ? 9 : 6;
  const heightMax = racked ? 16 : 9;
  const clearHeight = ri2(heightMin, heightMax);

  // ── Docks (rule 9: 1 per 5000–8000 sqft, min 1) ──────────────────────────
  const docksNode = overrides.docks !== undefined ? overrides.docks : rb2(0.75);
  const dockDoors = docksNode ? Math.max(1, Math.round(areaSqft / ri2(5000, 8000))) : null;

  // ── Hold capacity: correlated with size + racked ──────────────────────────
  const palletsPer = racked ? ri2(10, 14) : ri2(20, 25);
  const pallets = Math.round(areaSqft / palletsPer);
  const holdCapMT = Math.max(10, Math.round(pallets * 0.5));  // rough MT from pallets

  // ── Cold storage ──────────────────────────────────────────────────────────
  const coldStorage = overrides.coldStorage !== undefined ? overrides.coldStorage : (rb2(0.2) ? 'yes' : '');
  let coldTemp = '';
  let humidityControl = '';
  let blastFreezer = '';
  let blastCapMT = '';
  if (coldStorage === 'yes') {
    // Pharma: 2..8 C; frozen: -25..-18 C; chilled: -10..0 C (rule 5)
    const tempProfile = overrides.tempProfile || rl('pharma', 'frozen', 'chilled');
    if (tempProfile === 'pharma') coldTemp = '2..8';
    else if (tempProfile === 'frozen') coldTemp = '-25..-18';
    else coldTemp = '-10..0';
    humidityControl = coldTemp === '2..8' ? 'true' : (rb2(0.4) ? 'true' : 'false');
    // blast freezer only for frozen (rule 5)
    if (overrides.blastFreezer !== undefined) {
      blastFreezer = overrides.blastFreezer;
      blastCapMT = blastFreezer === 'yes' ? (overrides.blastCapMT || ri2(20, 200)) : '';
    } else if (tempProfile === 'frozen' && rb2(0.3)) {
      blastFreezer = 'yes';
      blastCapMT = ri2(20, 200);
    }
  }

  // ── Hazmat / DG & Fire NOC (rules 7 & 11) ──────────────────────────────────
  const canDG = cluster.dgAllowed;
  let fireNoc = overrides.fireNoc;
  let hazmat = overrides.hazmat;

  // DG always requires fire_noc=true (rule 7)
  if (fireNoc === 'false') {
    hazmat = ''; // cannot have hazmat without fire NOC
  } else if (hazmat === undefined) {
    hazmat = (canDG && rb2(0.3)) ? 'yes' : '';
  }
  if (fireNoc === undefined) {
    fireNoc = (hazmat === 'yes' || areaSqft > 20000) ? 'true' : (rb2(0.7) ? 'true' : 'false');
  }

  let hazmatClasses = '';
  if (hazmat === 'yes') {
    if (overrides.hazmatClasses) {
      hazmatClasses = overrides.hazmatClasses;
    } else {
      const cls2 = rb2(0.4) ? 'class_2' : null;
      const cls3 = rb2(0.5) ? 'class_3' : null;
      const cls8 = rb2(0.4) ? 'class_8' : null;
      const cls = [cls2, cls3, cls8].filter(Boolean);
      if (!cls.length) cls.push('class_3');  // at least one class
      hazmatClasses = cls.join('|');
    }
  }

  // ── Food grade (rule 6) ───────────────────────────────────────────────────
  const foodGrade = overrides.foodGrade !== undefined ? overrides.foodGrade
    : (type !== 'ftwz' && rb2(0.25) ? 'true' : 'false');

  // ── Open yard (general purpose) ───────────────────────────────────────────
  const openYard = overrides.openYard !== undefined ? overrides.openYard
    : (type === 'ftwz' ? (rb2(0.6) ? 'true' : 'false') : (rb2(0.35) ? 'true' : 'false'));

  // ── Transport (rule 12: 40–50%, more for large) ──────────────────────────
  const transportAvail = overrides.transportAvail !== undefined ? overrides.transportAvail
    : (areaSqft > 50000 ? rb2(0.6) : rb2(0.4)) ? 'true' : 'false';

  // ── Security & insurance ─────────────────────────────────────────────────
  const security = overrides.security !== undefined ? overrides.security : (rb2(0.65) ? 'yes' : '');
  const cctv = security === 'yes' ? (rb2(0.8) ? 'true' : 'false') : '';
  const guards24x7 = security === 'yes' ? (rb2(0.5) ? 'true' : 'false') : '';
  const insurance = overrides.insurance !== undefined ? overrides.insurance : (rb2(0.4) ? 'yes' : '');
  const insured = insurance === 'yes' ? 'true' : '';

  // ── Rent (rules 10): realistic per-sqft ranges per region ────────────────
  const [rMin, rMax] = cluster.rateRangeSqft;
  // Cold storage: 1.5×–2.5× multiplier (rule 5)
  const rateMultiplier = coldStorage === 'yes' ? (1.5 + rng_local() * 1.0) : 1.0;
  const rentPerSqft = parseFloat((rMin + rng_local() * (rMax - rMin)).toFixed(2)) * rateMultiplier;
  const rentPerSqm = parseFloat((rentPerSqft * SQFT_PER_SQM).toFixed(2));

  // Use per_sqm_month for all (simpler; seedwarehouses accepts both)
  const rentOnRequest = rb2(0.07) ? 'true' : 'false';
  const rentInr = rentOnRequest === 'true' ? '' : rentPerSqm;
  const rentBasis = 'per_sqm_month';

  // ── Lat/lng jitter (keep within cluster, not all pins on same point) ──────
  const lat = jitter(cluster.lat, 0.03);
  const lng = jitter(cluster.lng, 0.03);

  // ── Status (rule 13: ~85% open → live) ───────────────────────────────────
  const status = overrides.status || (rb2(0.85) ? 'live' : (rb2(0.5) ? 'unpublished' : 'live'));

  const seedId = `DEMO-${String(id).padStart(4, '0')}`;
  const baseName = warehouseName(cluster, type);

  return {
    // base cols
    seed: 'true',
    seed_id: seedId,
    name: `TEST-${baseName}`,
    status,
    city: cluster.city,
    locality: cluster.locality,
    postal_code: cluster.postal,
    country: 'IN',
    lat: f4(lat),
    lng: f4(lng),
    area_value: areaSqft,
    area_unit: 'sqft',
    rent_inr: rentInr,
    rent_basis: rentBasis,
    rent_on_request: rentOnRequest,
    description: `Demo listing ${seedId}: ${type} warehouse in ${cluster.locality}, ${cluster.city}.`,
    // warehouse root fields
    'warehouse.type': type,
    'warehouse.food_grade': foodGrade,
    'warehouse.open_yard': openYard,
    'warehouse.racked': racked ? 'true' : 'false',
    'warehouse.transport_available': transportAvail,
    'warehouse.fire_noc': fireNoc,
    'warehouse.hold_capacity_mt': holdCapMT,
    // attribute nodes
    cold_storage: coldStorage,
    'cold_storage.temperature': coldTemp,
    'cold_storage.humidity_control': humidityControl,
    blast_freezer: blastFreezer,
    'blast_freezer.capacity_mt': blastCapMT,
    hazmat: hazmat,
    'hazmat.classes': hazmatClasses,
    docks: docksNode ? 'yes' : '',
    'docks.dock_doors': dockDoors != null ? dockDoors : '',
    building: 'yes',   // always
    'building.construction': construction,
    'building.clear_height': clearHeight,
    'building.floor_load': ri2(2, 8),
    security,
    'security.cctv': cctv,
    'security.guards_24x7': guards24x7,
    insurance,
    'insurance.insured': insured,
    test_purpose: overrides.test_purpose || `cluster_${cluster.id}_${type}`,
    // metadata (not in CSV, used for reporting only)
    _cluster: cluster.id,
    _type: type,
  };
}

// ─── Coverage tracking ────────────────────────────────────────────────────────
function coverageKey(listing) {
  const m = {};
  m['warehouse.type'] = listing['warehouse.type'];
  m['warehouse.food_grade'] = listing['warehouse.food_grade'];
  m['warehouse.open_yard'] = listing['warehouse.open_yard'];
  m['warehouse.racked'] = listing['warehouse.racked'];
  m['warehouse.transport_available'] = listing['warehouse.transport_available'];
  m['warehouse.fire_noc'] = listing['warehouse.fire_noc'];
  m['cold_storage'] = listing['cold_storage'] || 'no';
  m['blast_freezer'] = (listing['blast_freezer'] === 'yes') ? 'yes' : 'no';
  m['hazmat'] = listing['hazmat'] || 'no';
  m['docks'] = listing['docks'] || 'no';
  m['building.construction'] = listing['building.construction'];
  m['security'] = listing['security'] || 'no';
  const classes = listing['hazmat.classes'] || '';
  m['hazmat.classes:class_2'] = classes.includes('class_2') ? 'present' : 'absent';
  m['hazmat.classes:class_3'] = classes.includes('class_3') ? 'present' : 'absent';
  m['hazmat.classes:class_8'] = classes.includes('class_8') ? 'present' : 'absent';
  return m;
}

function allPairs() {
  const dims = Object.keys(FILTER_DIMS);
  const pairs = [];
  for (let i = 0; i < dims.length; i++) {
    for (let j = i + 1; j < dims.length; j++) {
      const d1 = dims[i], d2 = dims[j];
      for (const v1 of FILTER_DIMS[d1]) {
        for (const v2 of FILTER_DIMS[d2]) {
          const pk = pairKey(d1, v1, d2, v2);
          if (!INVALID_PAIRS.has(pk)) pairs.push({ d1, v1, d2, v2 });
        }
      }
    }
  }
  return pairs;
}

function satisfiesPair(cov, d1, v1, d2, v2) { return cov[d1] === v1 && cov[d2] === v2; }

// ─── Main generation ──────────────────────────────────────────────────────────
function generate() {
  const listings = [];
  let id = 0;

  // Target distribution: General 55%, Bonded 30%, FTWZ 15%
  const TARGET = { general: 165, bonded: 90, ftwz: 45 };
  const countByType = { general: 0, bonded: 0, ftwz: 0 };

  // Helper to push if type quota not exceeded
  function add(cluster, type, overrides = {}) {
    if (type !== 'general' && type !== 'bonded' && type !== 'ftwz') return;
    if (countByType[type] >= TARGET[type] * 1.5) return;  // cap at 1.5× target
    if (!cluster.allowedTypes.includes(type)) return;
    id++;
    const l = buildListing(id, cluster, type, overrides);
    listings.push(l);
    countByType[type]++;
  }

  // ── Edge case 1: NO optional chips ───────────────────────────────────────
  id++;
  {
    const cl = CLUSTERS.find(c => c.id === 'bilaspur_gurugram');
    listings.push({
      seed: 'true', seed_id: `DEMO-${String(id).padStart(4, '0')}`,
      name: 'TEST-Bare Bones Storage Centre',
      status: 'live', city: cl.city, locality: cl.locality,
      postal_code: cl.postal, country: 'IN',
      lat: f4(cl.lat), lng: f4(cl.lng),
      area_value: 8000, area_unit: 'sqft',
      rent_inr: parseFloat((25 * SQFT_PER_SQM).toFixed(2)),
      rent_basis: 'per_sqm_month', rent_on_request: 'false',
      description: 'Edge case: general warehouse, no optional chips.',
      'warehouse.type': 'general', 'warehouse.food_grade': 'false',
      'warehouse.open_yard': 'false', 'warehouse.racked': 'false',
      'warehouse.transport_available': 'false', 'warehouse.fire_noc': 'false',
      'warehouse.hold_capacity_mt': 300,
      cold_storage: '', 'cold_storage.temperature': '', 'cold_storage.humidity_control': '',
      blast_freezer: '', 'blast_freezer.capacity_mt': '',
      hazmat: '', 'hazmat.classes': '',
      docks: '', 'docks.dock_doors': '',
      building: 'yes', 'building.construction': 'shed', 'building.clear_height': 7, 'building.floor_load': 3,
      security: '', 'security.cctv': '', 'security.guards_24x7': '',
      insurance: '', 'insurance.insured': '',
      test_purpose: 'edge_no_chips',
      _cluster: cl.id, _type: 'general',
    });
    countByType['general']++;
  }

  // ── Edge case 2: ALL valid chips (must be in a DG-allowed cluster) ────────
  id++;
  {
    const cl = CLUSTERS.find(c => c.id === 'taloja');
    listings.push({
      seed: 'true', seed_id: `DEMO-${String(id).padStart(4, '0')}`,
      name: 'TEST-All-Features Logistics Complex',
      status: 'live', city: cl.city, locality: cl.locality,
      postal_code: cl.postal, country: 'IN',
      lat: f4(cl.lat + 0.005), lng: f4(cl.lng + 0.005),
      area_value: 180000, area_unit: 'sqft',
      rent_inr: parseFloat((32 * SQFT_PER_SQM).toFixed(2)),
      rent_basis: 'per_sqm_month', rent_on_request: 'false',
      description: 'Edge case: all valid chips, general type, DG cluster.',
      'warehouse.type': 'general', 'warehouse.food_grade': 'true',
      'warehouse.open_yard': 'true', 'warehouse.racked': 'true',
      'warehouse.transport_available': 'true', 'warehouse.fire_noc': 'true',
      'warehouse.hold_capacity_mt': 2500,
      cold_storage: 'yes', 'cold_storage.temperature': '-25..-18', 'cold_storage.humidity_control': 'true',
      blast_freezer: 'yes', 'blast_freezer.capacity_mt': 150,
      hazmat: 'yes', 'hazmat.classes': 'class_2|class_3|class_8',
      docks: 'yes', 'docks.dock_doors': 24,
      building: 'yes', 'building.construction': 'peb', 'building.clear_height': 14, 'building.floor_load': 6,
      security: 'yes', 'security.cctv': 'true', 'security.guards_24x7': 'true',
      insurance: 'yes', 'insurance.insured': 'true',
      test_purpose: 'edge_all_chips',
      _cluster: cl.id, _type: 'general',
    });
    countByType['general']++;
  }

  // ── One listing per cluster, all three valid types where allowed ──────────
  for (const cl of CLUSTERS) {
    for (const type of cl.allowedTypes) {
      add(cl, type, { test_purpose: `cluster_coverage_${cl.id}_${type}` });
    }
  }

  // ── Individual filter value coverage ─────────────────────────────────────
  // For each dim/value not yet covered, force it in
  const covered = new Set();

  function markCovered(listing) {
    const cov = coverageKey(listing);
    for (const [dim, vals] of Object.entries(FILTER_DIMS)) {
      const cv = cov[dim];
      if (vals.includes(cv)) covered.add(`${dim}=${cv}`);
    }
  }
  for (const l of listings) markCovered(l);

  // Maps of which cluster+type to use for forcing each filter
  const dimForce = {
    'warehouse.type=ftwz': () => add(CLUSTERS.find(c => c.id === 'mundra'), 'ftwz'),
    'warehouse.type=bonded': () => add(CLUSTERS.find(c => c.id === 'nhava_sheva'), 'bonded'),
    'warehouse.type=general': () => add(CLUSTERS.find(c => c.id === 'hoskote'), 'general'),
    'warehouse.food_grade=true': () => add(CLUSTERS.find(c => c.id === 'oragadam'), 'general', { foodGrade: 'true' }),
    'warehouse.food_grade=false': () => add(CLUSTERS.find(c => c.id === 'oragadam'), 'general', { foodGrade: 'false' }),
    'warehouse.open_yard=true': () => add(CLUSTERS.find(c => c.id === 'manesar'), 'general', { openYard: 'true' }),
    'warehouse.open_yard=false': () => add(CLUSTERS.find(c => c.id === 'manesar'), 'general', { openYard: 'false' }),
    'warehouse.racked=true': () => add(CLUSTERS.find(c => c.id === 'hoskote'), 'general', { racked: true, construction: 'peb' }),
    'warehouse.racked=false': () => add(CLUSTERS.find(c => c.id === 'hoskote'), 'general', { racked: false }),
    'warehouse.transport_available=true': () => add(CLUSTERS.find(c => c.id === 'dankuni'), 'general', { transportAvail: 'true' }),
    'warehouse.transport_available=false': () => add(CLUSTERS.find(c => c.id === 'dankuni'), 'general', { transportAvail: 'false' }),
    'warehouse.fire_noc=true': () => add(CLUSTERS.find(c => c.id === 'bhiwandi'), 'general', { fireNoc: 'true', hazmat: '' }),
    'warehouse.fire_noc=false': () => add(CLUSTERS.find(c => c.id === 'vasai'), 'general', { fireNoc: 'false', hazmat: '', area_value: 8000 }),
    'cold_storage=yes': () => add(CLUSTERS.find(c => c.id === 'sriperumbudur'), 'general', { coldStorage: 'yes', tempProfile: 'pharma' }),
    'cold_storage=no': () => add(CLUSTERS.find(c => c.id === 'sriperumbudur'), 'general', { coldStorage: '' }),
    'blast_freezer=yes': () => add(CLUSTERS.find(c => c.id === 'oragadam'), 'bonded', { coldStorage: 'yes', tempProfile: 'frozen' }),
    'blast_freezer=no': () => add(CLUSTERS.find(c => c.id === 'oragadam'), 'general', { coldStorage: '' }),
    'hazmat=yes': () => add(CLUSTERS.find(c => c.id === 'taloja'), 'general', { hazmat: 'yes', fireNoc: 'true' }),
    'hazmat=no': () => add(CLUSTERS.find(c => c.id === 'bhiwandi'), 'general', { hazmat: '' }),
    'docks=yes': () => add(CLUSTERS.find(c => c.id === 'bhiwandi'), 'bonded', { docks: true }),
    'docks=no': () => add(CLUSTERS.find(c => c.id === 'vasai'), 'general', { docks: false }),
    'building.construction=peb': () => add(CLUSTERS.find(c => c.id === 'nelamangala'), 'general', { construction: 'peb' }),
    'building.construction=rcc': () => add(CLUSTERS.find(c => c.id === 'pune_chakan'), 'general', { construction: 'rcc' }),
    'building.construction=shed': () => add(CLUSTERS.find(c => c.id === 'vasai'), 'general', { construction: 'shed', racked: false }),
    'security=yes': () => add(CLUSTERS.find(c => c.id === 'manesar'), 'general', { security: 'yes' }),
    'security=no': () => add(CLUSTERS.find(c => c.id === 'greater_noida'), 'general', { security: '' }),
    'hazmat.classes:class_2=present': () => add(CLUSTERS.find(c => c.id === 'taloja'), 'general', { hazmat: 'yes', fireNoc: 'true', hazmatForce: 'class_2' }),
    'hazmat.classes:class_3=present': () => add(CLUSTERS.find(c => c.id === 'dahej'), 'general', { hazmat: 'yes', fireNoc: 'true', hazmatForce: 'class_3' }),
    'hazmat.classes:class_8=present': () => add(CLUSTERS.find(c => c.id === 'manesar'), 'general', { hazmat: 'yes', fireNoc: 'true', hazmatForce: 'class_8' }),
    'hazmat.classes:class_2=absent': () => add(CLUSTERS.find(c => c.id === 'bhiwandi'), 'general', { hazmat: '' }),
    'hazmat.classes:class_3=absent': () => add(CLUSTERS.find(c => c.id === 'bhiwandi'), 'general', { hazmat: '' }),
    'hazmat.classes:class_8=absent': () => add(CLUSTERS.find(c => c.id === 'bhiwandi'), 'general', { hazmat: '' }),
  };

  // Handle hazmatForce in buildListing override — patch the hazmat.classes
  const origBuild = buildListing;
  // We'll handle hazmatForce inline when we spot it in overrides below.

  for (const [key, fn] of Object.entries(dimForce)) {
    if (!covered.has(key)) {
      fn();
      for (const l of listings.slice(-1)) markCovered(l);
    }
  }

  // Fix hazmatForce: for listings that had hazmatForce, override hazmat.classes
  for (const l of listings) {
    if (l._hazmatForce) {
      l['hazmat.classes'] = l._hazmatForce;
      delete l._hazmatForce;
    }
  }

  // ── Pad with realistic random listings to reach ~300 total ───────────────
  let attempt = 0;
  while (listings.length < 300 && attempt < 10000) {
    attempt++;
    const cl = pick(CLUSTERS);
    // Weighted type draw: general 55%, bonded 30%, ftwz 15%
    const typeDraw = rng();
    let type;
    if (typeDraw < 0.55) type = 'general';
    else if (typeDraw < 0.85) type = 'bonded';
    else type = 'ftwz';
    if (!cl.allowedTypes.includes(type)) continue;
    // Don't overshoot individual type targets by more than 15%
    if (countByType[type] >= Math.ceil(TARGET[type] * 1.15)) continue;
    id++;
    const l = buildListing(id, cl, type);
    listings.push(l);
    countByType[type]++;
    markCovered(l);
  }

  // ── Pairwise coverage: generate targeted rows for missing pairs ───────────
  const pairs = allPairs();
  const coveredPairs = new Set();

  function markPairs(listing) {
    const cov = coverageKey(listing);
    for (const { d1, v1, d2, v2 } of pairs) {
      if (satisfiesPair(cov, d1, v1, d2, v2)) coveredPairs.add(pairKey(d1, v1, d2, v2));
    }
  }
  for (const l of listings) markPairs(l);

  for (const { d1, v1, d2, v2 } of pairs) {
    const pk = pairKey(d1, v1, d2, v2);
    if (coveredPairs.has(pk)) continue;

    // Find a cluster where both values are satisfiable
    let success = false;
    for (const cl of CLUSTERS) {
      const override = {};
      let feasible = true;

      // Apply d1=v1
      if (!applyOverride(cl, override, d1, v1)) { feasible = false; }
      // Apply d2=v2
      if (feasible && !applyOverride(cl, override, d2, v2)) { feasible = false; }
      // Fix dependencies
      if (feasible) fixDeps(override);

      // Check cluster allows the resulting type
      const type = override.type || cl.allowedTypes[0];
      if (!cl.allowedTypes.includes(type)) feasible = false;

      // DG check: hazmat requires dgAllowed cluster
      if (override.hazmat === 'yes' && !cl.dgAllowed) feasible = false;

      if (!feasible) continue;

      id++;
      const l = buildListing(id, cl, type, {
        ...override,
        test_purpose: `pair_${d1}_${v1}__${d2}_${v2}`.substring(0, 80),
      });
      listings.push(l);
      markPairs(l);
      markCovered(l);
      success = true;
      break;
    }
    if (!success) {
      // This pair is unreachable given our constraints — it's de-facto invalid
      INVALID_PAIRS.add(pk);
    }
  }

  return listings;
}

/** Apply a single filter dim=val to an override map; return false if infeasible */
function applyOverride(cluster, override, dim, val) {
  switch (dim) {
    case 'warehouse.type':
      if (!cluster.allowedTypes.includes(val)) return false;
      override.type = val;
      break;
    case 'warehouse.food_grade': override.foodGrade = val; break;
    case 'warehouse.open_yard': override.openYard = val; break;
    case 'warehouse.racked':
      override.racked = val === 'true';
      if (val === 'true') override.construction = override.construction !== 'shed' ? (override.construction || 'peb') : 'peb';
      break;
    case 'warehouse.transport_available': override.transportAvail = val; break;
    case 'warehouse.fire_noc':
      override.fireNoc = val;
      if (val === 'false' && override.hazmat === 'yes') return false;  // DG needs fire_noc
      break;
    case 'cold_storage':
      override.coldStorage = val;
      if (val === 'yes' && !override.tempProfile) override.tempProfile = 'pharma';
      break;
    case 'blast_freezer':
      if (val === 'yes') {
        override.coldStorage = 'yes';
        override.tempProfile = 'frozen';
        override.blastFreezer = 'yes';
      } else {
        override.blastFreezer = 'no';
      }
      break;
    case 'hazmat':
      override.hazmat = val;
      if (val === 'yes') {
        if (!cluster.dgAllowed) return false;
        if (override.fireNoc === 'false') return false;
        override.fireNoc = 'true';
      }
      break;
    case 'docks':
      override.docks = val === 'yes';
      break;
    case 'building.construction':
      override.construction = val;
      if (val === 'shed' && override.racked) return false;
      break;
    case 'security':
      override.security = val;
      break;
    case 'hazmat.classes:class_2':
      if (val === 'present') {
        override.hazmat = 'yes';
        if (!cluster.dgAllowed) return false;
        override.fireNoc = 'true';
        override.hazmatClasses = addClass(override.hazmatClasses, 'class_2');
      }
      break;
    case 'hazmat.classes:class_3':
      if (val === 'present') {
        override.hazmat = 'yes';
        if (!cluster.dgAllowed) return false;
        override.fireNoc = 'true';
        override.hazmatClasses = addClass(override.hazmatClasses, 'class_3');
      }
      break;
    case 'hazmat.classes:class_8':
      if (val === 'present') {
        override.hazmat = 'yes';
        if (!cluster.dgAllowed) return false;
        override.fireNoc = 'true';
        override.hazmatClasses = addClass(override.hazmatClasses, 'class_8');
      }
      break;
    default:
      break;
  }
  return true;
}

function addClass(existing, cls) {
  if (!existing) return cls;
  const parts = existing.split('|');
  if (!parts.includes(cls)) parts.push(cls);
  return parts.sort().join('|');
}

function fixDeps(override) {
  if (override.hazmat === 'yes') override.fireNoc = override.fireNoc || 'true';
  if (override.coldStorage === 'yes' && !override.tempProfile) override.tempProfile = 'pharma';
  if (override.construction === 'shed' && override.racked) {
    override.racked = false;
    override.construction = 'peb';
  }
}

// ─── Validation rules ─────────────────────────────────────────────────────────
function validateListings(listings) {
  const errors = [];

  for (const l of listings) {
    const id = l.seed_id;
    const type = l['warehouse.type'];
    const cl = CLUSTERS.find(c => c.id === l._cluster);

    // Rule 1: FTWZ only in port clusters
    if (type === 'ftwz' && cl && !cl.nearPort) {
      errors.push(`${id}: FTWZ in non-port cluster ${l._cluster}`);
    }

    // Rule 2: Bonded needs near_port OR near_airport OR near_rail
    if (type === 'bonded' && cl && !cl.nearPort && !cl.nearAirport && !cl.nearRail) {
      errors.push(`${id}: Bonded in cluster with no port/airport/rail proximity`);
    }

    // Rule 7: DG (hazmat=yes) must have fire_noc=true
    if (l.hazmat === 'yes' && l['warehouse.fire_noc'] !== 'true') {
      errors.push(`${id}: hazmat=yes but fire_noc=${l['warehouse.fire_noc']}`);
    }

    // Rule 7: DG only in allowed clusters
    if (l.hazmat === 'yes' && cl && !cl.dgAllowed) {
      errors.push(`${id}: hazmat in non-DG cluster ${l._cluster}`);
    }

    // Rule 8: racked requires height >= 9 m
    if (l['warehouse.racked'] === 'true' && l['building.clear_height'] < 9) {
      errors.push(`${id}: racked=true but clear_height=${l['building.clear_height']}`);
    }

    // Rule 8: shed + racked invalid
    if (l['building.construction'] === 'shed' && l['warehouse.racked'] === 'true') {
      errors.push(`${id}: shed construction + racked=true`);
    }

    // blast_freezer requires cold_storage=yes
    if (l.blast_freezer === 'yes' && l.cold_storage !== 'yes') {
      errors.push(`${id}: blast_freezer=yes without cold_storage=yes`);
    }

    // hazmat.classes requires hazmat=yes
    if (l['hazmat.classes'] && l.hazmat !== 'yes') {
      errors.push(`${id}: hazmat.classes set without hazmat=yes`);
    }

    // seed name must start with TEST-
    if (!l.name.startsWith('TEST-')) {
      errors.push(`${id}: name does not start with TEST-`);
    }
  }

  return errors;
}

// ─── CSV columns (must match baseCols + attrCols in rows.go exactly) ─────────
const COLUMNS = [
  'seed', 'seed_id', 'name', 'status', 'city', 'locality', 'postal_code', 'country',
  'lat', 'lng', 'area_value', 'area_unit', 'rent_inr', 'rent_basis', 'rent_on_request',
  'description',
  'cold_storage', 'cold_storage.temperature', 'cold_storage.humidity_control',
  'blast_freezer', 'blast_freezer.capacity_mt',
  'hazmat', 'hazmat.classes',
  'docks', 'docks.dock_doors',
  'building', 'building.construction', 'building.clear_height', 'building.floor_load',
  'security', 'security.cctv', 'security.guards_24x7',
  'insurance', 'insurance.insured',
  'warehouse.type', 'warehouse.food_grade', 'warehouse.open_yard', 'warehouse.racked',
  'warehouse.transport_available', 'warehouse.fire_noc', 'warehouse.hold_capacity_mt',
  'test_purpose',
];

function csvField(v) {
  const s = String(v == null ? '' : v);
  if (s.includes(',') || s.includes('"') || s.includes('\n'))
    return '"' + s.replace(/"/g, '""') + '"';
  return s;
}

// ─── Dry-run report ───────────────────────────────────────────────────────────
function report(listings) {
  const total = listings.length;
  console.log('\n╔══════════════════════════════════════════════════════════╗');
  console.log('║   DEMO DATASET — DRY-RUN REPORT                         ║');
  console.log('╚══════════════════════════════════════════════════════════╝\n');

  // ── Count by type ──────────────────────────────────────────────────────────
  const byType = { general: 0, bonded: 0, ftwz: 0 };
  for (const l of listings) byType[l['warehouse.type']]++;
  console.log(`Total rows: ${total}`);
  console.log(`  general : ${byType.general} (${pct(byType.general, total)}%)`);
  console.log(`  bonded  : ${byType.bonded} (${pct(byType.bonded, total)}%)`);
  console.log(`  ftwz    : ${byType.ftwz} (${pct(byType.ftwz, total)}%)\n`);

  // ── Count by cluster ──────────────────────────────────────────────────────
  const byCluster = {};
  for (const l of listings) byCluster[l._cluster] = (byCluster[l._cluster] || 0) + 1;
  console.log('── Cluster distribution ──');
  for (const cl of CLUSTERS) {
    const n = byCluster[cl.id] || 0;
    const flags = [
      cl.nearPort ? 'PORT' : null,
      cl.nearAirport ? 'AIRPORT' : null,
      cl.nearRail ? 'RAIL' : null,
      cl.dgAllowed ? 'DG' : null,
    ].filter(Boolean).join(',');
    console.log(`  ${cl.id.padEnd(24)} ${String(n).padStart(3)} listings  [${flags}]`);
  }

  // ── Single-filter coverage ────────────────────────────────────────────────
  console.log('\n── Single-filter coverage ──');
  const singleCov = {};
  for (const [dim, vals] of Object.entries(FILTER_DIMS)) {
    singleCov[dim] = {};
    for (const v of vals) singleCov[dim][v] = 0;
  }
  for (const l of listings) {
    const cov = coverageKey(l);
    for (const [dim, vals] of Object.entries(FILTER_DIMS)) {
      const cv = cov[dim];
      if (cv in singleCov[dim]) singleCov[dim][cv]++;
    }
  }
  let allSingle = true;
  for (const [dim, vals] of Object.entries(singleCov)) {
    for (const [val, count] of Object.entries(vals)) {
      const ok = count >= 1;
      if (!ok) allSingle = false;
      console.log(`  ${ok ? '✓' : '✗ MISSING'} ${dim}=${val}: ${count}`);
    }
  }

  // ── Pairwise coverage ─────────────────────────────────────────────────────
  const pairs = allPairs();
  const pairCounts = {};
  for (const { d1, v1, d2, v2 } of pairs) pairCounts[pairKey(d1, v1, d2, v2)] = 0;
  for (const l of listings) {
    const cov = coverageKey(l);
    for (const { d1, v1, d2, v2 } of pairs) {
      if (satisfiesPair(cov, d1, v1, d2, v2)) pairCounts[pairKey(d1, v1, d2, v2)]++;
    }
  }
  const missing = Object.entries(pairCounts).filter(([, c]) => c === 0);
  console.log(`\n── Pairwise coverage: ${pairs.length - missing.length}/${pairs.length} valid pairs covered ──`);
  if (missing.length === 0) {
    console.log('  ✓ All valid pairs covered!');
  } else {
    for (const [pk] of missing.slice(0, 20)) console.log(`  ✗ MISSING: ${pk}`);
    if (missing.length > 20) console.log(`  ... and ${missing.length - 20} more`);
  }

  // ── Invalid / impossible pairs (skipped) ─────────────────────────────────
  console.log(`\n── Skipped invalid combos (${INVALID_PAIRS.size}) ──`);
  for (const pk of [...INVALID_PAIRS].sort().slice(0, 15)) {
    console.log(`  ✗ (invalid) ${pk}`);
  }
  if (INVALID_PAIRS.size > 15) console.log(`  ... and ${INVALID_PAIRS.size - 15} more`);

  // ── Validation rules check ────────────────────────────────────────────────
  console.log('\n── Rule validation ──');
  const errors = validateListings(listings);
  const ruleChecks = [
    ['Rule 1: FTWZ only in port clusters', errors.filter(e => e.includes('FTWZ in non-port'))],
    ['Rule 2: Bonded near port/airport/rail', errors.filter(e => e.includes('Bonded in cluster'))],
    ['Rule 7: DG → fire_noc=true', errors.filter(e => e.includes('fire_noc'))],
    ['Rule 7: DG only in allowed clusters', errors.filter(e => e.includes('non-DG cluster'))],
    ['Rule 8: racked → height ≥ 9 m', errors.filter(e => e.includes('clear_height'))],
    ['Rule 8: shed + racked invalid', errors.filter(e => e.includes('shed construction'))],
    ['Structural: blast_freezer → cold_storage=yes', errors.filter(e => e.includes('blast_freezer'))],
    ['Structural: hazmat.classes → hazmat=yes', errors.filter(e => e.includes('hazmat.classes'))],
  ];
  for (const [label, errs] of ruleChecks) {
    console.log(`  ${errs.length === 0 ? '✓' : `✗ (${errs.length} violations)`} ${label}`);
    for (const e of errs.slice(0, 3)) console.log(`      → ${e}`);
  }
  if (errors.length === 0) console.log('\n  ✓ All rules pass!\n');
  else console.log(`\n  ✗ ${errors.length} total rule violations — fix before uploading!\n`);

  console.log('══════════════════════════════════════════════════════════\n');
}

function pct(n, total) { return total ? Math.round(n * 100 / total) : 0; }

// ─── Main ─────────────────────────────────────────────────────────────────────
function main() {
  const listings = generate();
  console.log(`Generated ${listings.length} listings.`);

  if (DRY_RUN) {
    report(listings);
    console.log('--dry-run: CSV not written.');
    return;
  }

  // Write CSV (strip internal _cluster / _type keys)
  const header = COLUMNS.map(csvField).join(',');
  const lines = [header];
  for (const l of listings) {
    lines.push(COLUMNS.map(col => csvField(l[col] ?? '')).join(','));
  }
  fs.mkdirSync(path.dirname(OUT_FILE), { recursive: true });
  fs.writeFileSync(OUT_FILE, lines.join('\n') + '\n', 'utf8');
  console.log(`\nCSV written → ${OUT_FILE}`);
  console.log(`Rows: ${listings.length}   Columns: ${COLUMNS.length}`);
  console.log('\nNext steps:');
  console.log('  node scripts/generateDataset.js --dry-run   # review coverage');
  console.log(`  go run ./cmd/seedwarehouses --with-tree --csv ${OUT_FILE}`);
}

main();
