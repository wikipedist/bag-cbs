# BAG–CBS Settlement Population

Produces annual resident population figures per Dutch settlement (*woonplaats*) by
combining the national address registry (BAG) with CBS population statistics. The result
is a year-by-year population time series per settlement, suitable for use on Wikipedia.

## Background

Two complementary Dutch government datasets are involved:

- **BAG** (*Basisregistratie Adressen en Gebouwen*) — the authoritative address registry,
  maintained by Kadaster. Every address links to a *woonplaats* (settlement).
- **CBS** (*Centraal Bureau voor de Statistiek*) — Statistics Netherlands publishes
  resident counts at *postcode area* (PC4) and *neighbourhood* (*buurt*) level, but never
  at settlement level. Postcode and CBS area boundaries regularly cut across settlement
  boundaries.

This project bridges the gap by counting how many BAG addresses each settlement
contributes to every postcode and CBS area, then picking the best-fitting source per
settlement.

## Accuracy

Validated against official CBS municipality totals across 2015–2024 (3,642
municipality-years):

| Threshold | Coverage |
|---|---|
| ±2% | 99.9% |
| ±5% | 100.0% |

No municipality-year exceeds 5%. The largest residual is Oldambt (1895) at ~+450 (~1.2%)
every year — a real CBS-side boundary disagreement below `analyze_outputs`'s chronic
threshold.

The summary CSV also includes a `residents_scaled` column that redistributes each
municipality's residual across its settlements, weighted by mapping unconfidence — so
per-municipality sums equal the official CBS totals by construction (within integer
rounding). The unscaled `residents` column is what the accuracy table above describes
and what `analyze_outputs` validates against.

2025 is excluded because CBS hasn't published postcode kerncijfers for it yet — the
comparison would otherwise be circular. `analyze_outputs` flags this as `SOURCE_DROPOUT`.

## How it works

### `bag_tool` — addresses to settlements

Reads BAG XML extracts and produces per-address settlement assignments.

### `cbs_tool` — codes to settlements, then residents

For each year, `cbs_tool` builds two address-count tries from BAG's assignments — one
over postcodes (PC4 → PC5 → PC6) and one over CBS areas (municipality → district →
neighbourhood) — where each node records the per-settlement address count.

**Code assignment.** Starting from each root, if all addresses belong to one settlement
the whole code goes there; otherwise the algorithm recurses into children. At a "mixed
leaf" (no further split available) the resolution order is:

1. **Merge** — settlements that are aliases of the same canonical ID via
   `config/bag_settlement_splits.json` (settlements spanning two municipalities).
2. **Majority** — one settlement holds ≥ 75% of the addresses (≥ 50% for small samples).
3. **Ancestor majority** — nearest ancestor where one settlement holds ≥ 75%.
4. **Fallback** — settlement that dominates the root code overall.

Postcode tries also **snap outliers** (a leaf with ≤ 2 addresses in a minority settlement
is treated as a stray boundary artefact and reassigned to the root-dominant settlement).
After assignment, code sets are compressed where it reduces the number of independent
CBS rounding terms.

**Source selection.** For each settlement, two candidates are scored by *settlement
addresses covered* = total addresses in the assigned codes × match% (the fraction
belonging to this settlement). The source covering more addresses wins; within 1%
(boundary noise) the source with fewer codes wins.

**Conflict pass.** A CBS *wijk* often spans several BAG settlements (Midsland on
Terschelling absorbs six adjacent hamlets; Kerkrade's wijk includes part of Eygelshoven).
When a CBS-decided settlement's wijk carries ≥ 50 BAG addresses from other settlements,
those settlements form a cluster and commit to a single source — majority of the original
decisions, tiebreak by coverage. This kills the double-count where the dominant
settlement claims the whole wijk via CBS while smaller neighbours independently claim
the overlapping addresses via PC4. Clean per-settlement CBS decisions are untouched. If
a cluster lands on CBS, small absorbed settlements show 0 residents — CBS itself doesn't
break them out; their inhabitants are counted in the dominant settlement's share.

**Residents.** Sum CBS's PC4 kerncijfers for postcode-decided settlements, KWB
*wijk*/*buurt* kerncijfers for CBS-decided. If a settlement's chosen source has no data
for a year, it falls back to the other source.

### Address universe filtering

The postcode map is restricted to addresses appearing in CBS's `postcode-huisnummer`
file, so both sources measure over the same set. Disable with `--pc6-filter=false`.

## Setup

Go 1.24+. Build the three tools once from the project root (add `.exe` on Windows):

```
go build -o bag_tool ./cmd/bag_tool/
go build -o cbs_tool ./cmd/cbs_tool/
go build -o analyze_outputs ./cmd/analyze_outputs/
```

### Input data

```
input/
├── bagextract/
│   ├── 9999NUM{DDMMYYYY}/           # Nummeraanduidingen  (addresses)
│   ├── 9999OPR{DDMMYYYY}/           # Openbare ruimten    (street names)
│   ├── 9999VBO{DDMMYYYY}/           # Verblijfsobjecten   (buildings)
│   ├── 9999WPL{DDMMYYYY}/           # Woonplaatsen        (settlements)
│   └── GEM-WPL-RELATIE-{DDMMYYYY}/  # Settlement–municipality links
└── cbs/
    ├── kerncijfers-postcode/
    │   └── cbs_pc4_{year}_vol.gpkg
    ├── postcode-huisnummer-cbs/
    │   └── pc6hnr{YYYY}0801_gwb.csv
    └── kerncijfers-cbs-wijk-buurt/
        └── kwb-{year}.xls  (or .xlsx)
```

| Source | Download |
|---|---|
| BAG 2.0 extract (*Landelijke download*; extract each per-type ZIP into its own subdir) | <https://www.kadaster.nl/zakelijk/producten/adressen-en-gebouwen/bag-2.0-extract> |
| CBS Kerncijfers per postcode (GeoPackage) | <https://www.cbs.nl/nl-nl/dossier/nederland-regionaal/geografische-data/gegevens-per-postcode> |
| CBS postcode-huisnummer mapping (replace the year in the URL) | <https://www.cbs.nl/nl-nl/maatwerk/2019/42/buurt-wijk-en-gemeente-2019-voor-postcode-huisnummer> |
| CBS Kerncijfers wijken en buurten (XLS/XLSX) | <https://www.cbs.nl/nl-nl/reeksen/kerncijfers-wijken-en-buurten> |

### Configuration

| File | Purpose |
|---|---|
| `config/cbs_config.json` | Per-year CBS input filenames. Edit after CBS publishes a new edition. |
| `config/bag_settlement_splits.json` | Alias → canonical settlement ID for settlements that span two municipalities. |
| `config/cbs_overrides.csv` | Per-settlement, per-year source exclusion when CBS data is known wrong. Example: PC4 5256 in CBS-PC4-2018 reports 5,470 residents for Heusden (true value ~1,325) — `2018,3518,postcode,…` forces CBS area data instead. |

## Running

```
./bag_tool 2024                      # address-to-settlement maps for one year
./bag_tool 2019-2024                 # a range

./cbs_tool 2024                      # settlement populations
./cbs_tool                           # all years in cbs_config.json
./cbs_tool --pc6-filter=false 2024

./analyze_outputs                    # cross-year validation across output/
```

`analyze_outputs` prints resident spikes, postcode/CBS mapping churn, source decision
flips, source divergence, and municipality-check anomalies. Needs at least three years
of output.

## Output

All files in `output/`. `{MM}` is the snapshot month written by `bag_tool` (default `01`
and `08`); `cbs_tool` reads the `08` snapshot.

| File | Contents |
|---|---|
| `bag_{year}_{MM}_settlements.csv` | Active settlements: BAG ID, name, municipality |
| `bag_{year}_{MM}_postcode6_settlement_address_map.csv` | Per-address settlement assignment |
| `bag_{year}_{MM}_postcode_settlement_address_count.csv` | Postcode × settlement address counts |
| `bag_{year}_{MM}_settlement_housing_stats.csv` | Per-settlement building purpose counts |
| `cbs_bag_{year}_postcode_map[_compact].csv` | Settlement → postcode mapping (raw and compressed) |
| `cbs_bag_{year}_cbs_map[_compact].csv` | Settlement → CBS area mapping (raw and compressed) |
| `cbs_bag_{year}_postcode_decisions.csv` | Per-postcode mixed-leaf conflict resolutions |
| `cbs_bag_{year}_cbs_decisions.csv` | Per-CBS-area mixed-leaf conflict resolutions (when present) |
| `cbs_bag_{year}_decisions.csv` | Per-settlement source choice with coverage metrics |
| `cbs_bag_{year}_postcode_residents.csv` | Residents derived from postcode source |
| `cbs_bag_{year}_cbscode_residents.csv` | Residents derived from CBS area source |
| `cbs_bag_{year}_summary.csv` | **Final per-settlement resident count.** Also includes `residents_scaled` — the same count after redistributing each municipality's residual (CBS official total minus settlement sum) across its settlements, weighted by (1 − match%) × addresses so confident matches stay put and the boundary error lands on the unconfident ones. |
| `cbs_bag_{year}_municipality_check.csv` | Settlement sum vs official CBS municipality total |

## License

Released into the public domain under [The Unlicense](LICENSE).
