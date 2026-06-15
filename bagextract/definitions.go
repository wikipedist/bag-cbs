package bagextract

import (
	"fmt"
	"strconv"
	"strings"
)

// BAGDate is encoded as YYYYMMDD in an int32. Zero means "no date".
type BAGDate int32

func NewDate(year, month, day int) BAGDate {
	return BAGDate(year*10000 + month*100 + day)
}

func ParseDate(s string) BAGDate {
	s = strings.TrimSpace(s)
	switch len(s) {
	case 10: // yyyy-mm-dd
		y, e1 := strconv.Atoi(s[0:4])
		m, e2 := strconv.Atoi(s[5:7])
		d, e3 := strconv.Atoi(s[8:10])
		if e1 != nil || e2 != nil || e3 != nil {
			return 0
		}
		return NewDate(y, m, d)
	case 8: // yyyymmdd (GEM-WPL tijdvak)
		y, e1 := strconv.Atoi(s[0:4])
		m, e2 := strconv.Atoi(s[4:6])
		d, e3 := strconv.Atoi(s[6:8])
		if e1 != nil || e2 != nil || e3 != nil {
			return 0
		}
		return NewDate(y, m, d)
	}
	return 0
}

func (d BAGDate) Year() int  { return int(d) / 10000 }
func (d BAGDate) Month() int { return (int(d) / 100) % 100 }
func (d BAGDate) Day() int   { return int(d) % 100 }
func (d BAGDate) String() string {
	return fmt.Sprintf("%04d-%02d-%02d", d.Year(), d.Month(), d.Day())
}

// NamingStatus (StatusNaamgeving)
type NamingStatus uint8

const (
	NamingNone    NamingStatus = 0
	NamingIssued  NamingStatus = 1
	NamingRevoked NamingStatus = 2
)

func ParseNamingStatus(s string) NamingStatus {
	switch s {
	case "Naamgeving uitgegeven":
		return NamingIssued
	case "Naamgeving ingetrokken":
		return NamingRevoked
	}
	return NamingNone
}

// SettlementStatus (WoonplaatsStatus)
type SettlementStatus uint8

const (
	SettlementDesignated SettlementStatus = iota
	SettlementRevoked
	SettlementUnknown // sentinel for strings ParseSettlementStatus does not recognise
)

func ParseSettlementStatus(s string) SettlementStatus {
	switch s {
	case "Woonplaats aangewezen":
		return SettlementDesignated
	case "Woonplaats ingetrokken":
		return SettlementRevoked
	}
	return SettlementUnknown
}

// AccommodationStatus (VerblijfsobjectStatus)
type AccommodationStatus uint8

const (
	AccommodationFormed AccommodationStatus = iota
	AccommodationNotRealized
	AccommodationInUseNotMeasured
	AccommodationInUse
	AccommodationRevoked
	AccommodationOutOfUse
	AccommodationUnderRenovation
	AccommodationIncorrectlyRegistered
	AccommodationUnknown // sentinel for strings ParseAccommodationStatus does not recognise
)

func ParseAccommodationStatus(s string) AccommodationStatus {
	switch s {
	case "Verblijfsobject gevormd":
		return AccommodationFormed
	case "Niet gerealiseerd verblijfsobject":
		return AccommodationNotRealized
	case "Verblijfsobject in gebruik (niet ingemeten)":
		return AccommodationInUseNotMeasured
	case "Verblijfsobject in gebruik":
		return AccommodationInUse
	case "Verblijfsobject buiten gebruik":
		return AccommodationOutOfUse
	case "Verbouwing verblijfsobject":
		return AccommodationUnderRenovation
	case "Verblijfsobject ten onrechte opgevoerd":
		return AccommodationIncorrectlyRegistered
	case "Verblijfsobject ingetrokken":
		return AccommodationRevoked
	}
	return AccommodationUnknown
}

// BuildingPurpose (Gebruiksdoel) as bit flags in a uint16.
type BuildingPurpose uint16

const (
	PurposeNone        BuildingPurpose = 0
	PurposeResidential BuildingPurpose = 1 << 0  // woonfunctie
	PurposeAssembly    BuildingPurpose = 1 << 1  // bijeenkomstfunctie
	PurposeCell        BuildingPurpose = 1 << 2  // celfunctie
	PurposeHealthcare  BuildingPurpose = 1 << 3  // gezondheidszorgfunctie
	PurposeIndustrial  BuildingPurpose = 1 << 4  // industriefunctie
	PurposeOffice      BuildingPurpose = 1 << 5  // kantoorfunctie
	PurposeLodging     BuildingPurpose = 1 << 6  // logiesfunctie
	PurposeEducation   BuildingPurpose = 1 << 7  // onderwijsfunctie
	PurposeSport       BuildingPurpose = 1 << 8  // sportfunctie
	PurposeRetail      BuildingPurpose = 1 << 9  // winkelfunctie
	PurposeOther       BuildingPurpose = 1 << 10 // overige gebruiksfunctie
)

var AllPurposes = []struct {
	Flag BuildingPurpose
	Name string
}{
	{PurposeResidential, "residential"},
	{PurposeAssembly, "assembly"},
	{PurposeCell, "cell"},
	{PurposeHealthcare, "healthcare"},
	{PurposeIndustrial, "industrial"},
	{PurposeOffice, "office"},
	{PurposeLodging, "lodging"},
	{PurposeEducation, "education"},
	{PurposeSport, "sport"},
	{PurposeRetail, "retail"},
	{PurposeOther, "other"},
}

func ParseBuildingPurpose(s string) BuildingPurpose {
	switch s {
	case "woonfunctie":
		return PurposeResidential
	case "bijeenkomstfunctie":
		return PurposeAssembly
	case "celfunctie":
		return PurposeCell
	case "gezondheidszorgfunctie":
		return PurposeHealthcare
	case "industriefunctie":
		return PurposeIndustrial
	case "kantoorfunctie":
		return PurposeOffice
	case "logiesfunctie":
		return PurposeLodging
	case "onderwijsfunctie":
		return PurposeEducation
	case "sportfunctie":
		return PurposeSport
	case "winkelfunctie":
		return PurposeRetail
	case "overige gebruiksfunctie":
		return PurposeOther
	}
	return PurposeNone
}

func (p BuildingPurpose) Names() []string {
	var names []string
	for _, entry := range AllPurposes {
		if p&entry.Flag != 0 {
			names = append(names, strings.ToUpper(entry.Name))
		}
	}
	return names
}

// ID types
type (
	SettlementID    int32
	PublicSpaceID   int64
	AddressID       int64
	AccommodationID int64
)

// Postcode (4-digit number + optional 2-letter suffix).
type BAGPostcode struct {
	Digits  uint16
	Letters string // "" = PC4 only
}

// ParsePostcode6 parses a 6-character Dutch postcode (4 digits 1000-9999 + 2 letters).
// Anything else returns the zero BAGPostcode so downstream code can reject it via
// `Postcode.Digits != 0` without having to second-guess malformed values.
func ParsePostcode6(s string) BAGPostcode {
	s = strings.TrimSpace(s)
	if len(s) != 6 {
		return BAGPostcode{}
	}
	digits, err := strconv.Atoi(s[:4])
	if err != nil || digits < 1000 {
		return BAGPostcode{}
	}
	return BAGPostcode{Digits: uint16(digits), Letters: strings.ToUpper(s[4:6])}
}

func (p BAGPostcode) String() string {
	if p.Letters == "" {
		return strconv.Itoa(int(p.Digits))
	}
	return strconv.Itoa(int(p.Digits)) + p.Letters
}

// HouseIdentifier holds huisnummer + optional huisletter + optional toevoeging.
type HouseIdentifier struct {
	Number   uint32
	Letter   string
	Addition string
}

func (h HouseIdentifier) VariantStr() string {
	if h.Letter != "" && h.Addition != "" {
		return h.Letter + "-" + h.Addition
	}
	if h.Letter != "" {
		return h.Letter
	}
	return h.Addition
}

// Address (Nummeraanduiding)
type Address struct {
	ID             AddressID
	House          HouseIdentifier
	Postcode       BAGPostcode
	SettlementID   SettlementID // 0 = derive from public space
	PublicSpaceIDs []PublicSpaceID
	Status         NamingStatus
	StartDate      BAGDate
	EndDate        BAGDate // 0 = no end
}

// AddressKey identifies an address by PC6 postcode and house number (used by cbs_tool).
// Letter/addition variants are intentionally collapsed: ReadAddressMapCSV merges all
// "12A", "12B", … rows at the same (postcode, 12) into one entry, matching CBS's PC6
// granularity so each physical address contributes exactly once to the trie counts.
type AddressKey struct {
	Postcode    string
	HouseNumber uint32
}

// AddressSettlementMap maps (postcode, housenumber) to the set of BAG settlement IDs.
type AddressSettlementMap map[AddressKey]map[SettlementID]struct{}

// PublicSpace (OpenbareRuimte)
type PublicSpace struct {
	ID           PublicSpaceID
	SettlementID SettlementID
	Status       NamingStatus
	StartDate    BAGDate
	EndDate      BAGDate
}

// Accommodation (Verblijfsobject)
type Accommodation struct {
	ID        AccommodationID
	AddressID AddressID
	Purposes  BuildingPurpose
	Status    AccommodationStatus
	StartDate BAGDate
	EndDate   BAGDate
}

// Settlement (Woonplaats)
type Settlement struct {
	ID        SettlementID
	Name      string
	Status    SettlementStatus
	StartDate BAGDate
	EndDate   BAGDate
}

// SettlementInfo holds the display data for a settlement loaded from the per-year
// settlements CSV that bag_tool produces (used by cbs_tool to look up names and
// fall back to BAG's GEM-WPL relation when no CBS code resolves a municipality).
type SettlementInfo struct {
	Name           string
	MunicipalityID int32 // -1 if absent
}

// SettlementInfoMap maps SettlementID to SettlementInfo.
type SettlementInfoMap map[SettlementID]SettlementInfo

// SettlementMunicipalityRef (GEM-WPL)
type SettlementMunicipalityRef struct {
	SettlementID   SettlementID
	MunicipalityID int32
	StartDate      BAGDate
	EndDate        BAGDate
}

// Dataset holds all loaded BAG data.
type Dataset struct {
	SettlementMunicipality []SettlementMunicipalityRef
	Settlements            []Settlement
	PublicSpaces           []PublicSpace
	Accommodations         []Accommodation
	Addresses              []Address
}

// DataType identifies which BAG dataset to load.
type DataType int

const (
	DataSettlementMunicipality DataType = iota
	DataSettlements
	DataPublicSpaces
	DataAccommodations
	DataAddresses
)

var LoadOrder = []DataType{
	DataSettlementMunicipality,
	DataSettlements,
	DataPublicSpaces,
	DataAccommodations,
	DataAddresses,
}

func (dt DataType) FolderPrefix() string {
	switch dt {
	case DataSettlements:
		return "9999WPL"
	case DataAddresses:
		return "9999NUM"
	case DataPublicSpaces:
		return "9999OPR"
	case DataAccommodations:
		return "9999VBO"
	case DataSettlementMunicipality:
		return "GEM-WPL-RELATIE-"
	}
	return ""
}

// FolderSuffix returns the DDMMYYYY suffix used in BAG extract folder names.
func (d BAGDate) FolderSuffix() string {
	return fmt.Sprintf("%02d%02d%04d", d.Day(), d.Month(), d.Year())
}
