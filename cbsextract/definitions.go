// Package cbsextract provides types and readers for CBS (Statistics Netherlands) data.
package cbsextract

import "bag/util"

// CBSPostcode is a 4-, 5-, or 6-character postcode string (PC4 / PC5 / PC6).
type CBSPostcode string

func (p CBSPostcode) Depth() int {
	switch len(p) {
	case 4:
		return 0
	case 5:
		return 1
	default:
		return 2
	}
}

func (p CBSPostcode) Level(depth int) util.TrieKey {
	if depth <= 0 {
		return CBSPostcode(p[:4])
	}
	if depth == 1 && len(p) > 4 {
		return CBSPostcode(p[:5])
	}
	return p
}

func (p CBSPostcode) String() string { return string(p) }

// CBSAreaCode is a 4-, 6-, or 8-character area code (municipality / district / neighbourhood).
type CBSAreaCode string

func (c CBSAreaCode) Depth() int {
	switch len(c) {
	case 4:
		return 0
	case 6:
		return 1
	default:
		return 2
	}
}

func (c CBSAreaCode) Level(depth int) util.TrieKey {
	if depth <= 0 {
		return CBSAreaCode(c[:4])
	}
	if depth == 1 && len(c) > 4 {
		return CBSAreaCode(c[:6])
	}
	return c
}

func (c CBSAreaCode) String() string { return string(c) }

// CBSDataType indicates which data source was chosen for a settlement's resident count.
type CBSDataType int

const (
	CBSDataNone     CBSDataType = 0
	CBSDataPostcode CBSDataType = 1
	CBSDataCBS      CBSDataType = 2
)

func (t CBSDataType) String() string {
	switch t {
	case CBSDataPostcode:
		return "postcode"
	case CBSDataCBS:
		return "cbs"
	default:
		return "none"
	}
}

// ParseCBSDataType parses "postcode" or "cbs" into a CBSDataType.
func ParseCBSDataType(s string) (CBSDataType, bool) {
	switch s {
	case "postcode":
		return CBSDataPostcode, true
	case "cbs":
		return CBSDataCBS, true
	}
	return CBSDataNone, false
}

// CBSAddressKey identifies an address by PC6 postcode and house number.
type CBSAddressKey struct {
	Postcode    CBSPostcode
	HouseNumber int
}

// CBSAreaStats holds per-area-code stats from the Kerncijfers Wijk en Buurtkaart.
type CBSAreaStats struct {
	Residents         int
	AreaLandHectares  int
	AreaWaterHectares int
	AvgHomeValueWOZ   int // average WOZ home value in thousands of euros; 0 = not published
}

// Map types used throughout the CBS pipeline.
type (
	PostcodeResidentsMap map[CBSPostcode]int
	AreaCodeStatsMap     map[CBSAreaCode]CBSAreaStats
	PC6AddressMap        map[CBSAddressKey]CBSAreaCode
)

// PostcodeNDataset describes one CBS postcode residents file.
type PostcodeNDataset struct {
	File  string
	Query string // SQL query (for .gpkg) or column name (for .zip DBF)
}

// PostcodeDataset groups PC4/PC5/PC6 datasets for one year.
type PostcodeDataset struct {
	PC4 PostcodeNDataset
	PC5 PostcodeNDataset
	PC6 PostcodeNDataset
}

// AddressFileDataset describes a CBS PC6→buurt address mapping file.
type AddressFileDataset struct {
	File          string
	Delimiter     string
	ZipMember     string // "" if not inside a ZIP
	CBSCodeColumn int    // 0-based column index of the buurt code (default 2)
}

// Config holds all CBS data-file configuration loaded from cbs_config.json.
type Config struct {
	PostcodeDatasets map[int]PostcodeDataset
	AddressFiles     map[int]AddressFileDataset
	AreaStatsFiles   map[int]string // year → KWB filename (in kerncijfers-cbs-wijk-buurt/)
}
