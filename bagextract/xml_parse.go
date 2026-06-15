package bagextract

import (
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ProgressFunc reports progress: current, total, status message.
type ProgressFunc func(current, total int, status string)

// textContent reads character data until the current element's end tag.
func textContent(dec *xml.Decoder) string {
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return b.String()
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.Write(t)
		case xml.EndElement:
			return b.String()
		case xml.StartElement:
			_ = dec.Skip()
		}
	}
}

// skipToEnd discards all tokens until the named end element.
func skipToEnd(dec *xml.Decoder, localName string) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		if ee, ok := tok.(xml.EndElement); ok && ee.Name.Local == localName {
			return
		}
	}
}

// parseValidityDates reads the beginGeldigheid / eindGeldigheid fields from a BAG voorkomen element.
func parseValidityDates(dec *xml.Decoder) (start, end BAGDate) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "beginGeldigheid":
				start = ParseDate(textContent(dec))
			case "eindGeldigheid":
				end = ParseDate(textContent(dec))
			case "Voorkomen":
				// Don't skip: beginGeldigheid and eindGeldigheid are nested inside this element.
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "voorkomen" {
				return
			}
		}
	}
}

// parsePeriodDates reads the begindatum / einddatum fields from a BAG tijdvakgeldigheid element.
func parsePeriodDates(dec *xml.Decoder) (start, end BAGDate) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "begindatumTijdvakGeldigheid":
				start = ParseDate(textContent(dec))
			case "einddatumTijdvakGeldigheid":
				end = ParseDate(textContent(dec))
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "tijdvakgeldigheid" {
				return
			}
		}
	}
}

func parsePublicSpaceRefs(dec *xml.Decoder) []PublicSpaceID {
	var ids []PublicSpaceID
	for {
		tok, err := dec.Token()
		if err != nil {
			return ids
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "OpenbareRuimteRef" {
				if id, err := strconv.ParseInt(textContent(dec), 10, 64); err == nil {
					ids = append(ids, PublicSpaceID(id))
				}
			} else {
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "ligtAan" {
				return ids
			}
		}
	}
}

func parseSettlementRef(dec *xml.Decoder) SettlementID {
	for {
		tok, err := dec.Token()
		if err != nil {
			return 0
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "WoonplaatsRef" {
				id, _ := strconv.ParseInt(textContent(dec), 10, 32)
				skipToEnd(dec, "ligtIn")
				return SettlementID(id)
			}
			_ = dec.Skip()
		case xml.EndElement:
			return 0
		}
	}
}

func parseInnerID(dec *xml.Decoder, endTag string) int64 {
	for {
		tok, err := dec.Token()
		if err != nil {
			return 0
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "identificatie" {
				id, parseErr := strconv.ParseInt(textContent(dec), 10, 64)
				skipToEnd(dec, endTag)
				if parseErr != nil {
					return 0
				}
				return id
			}
			_ = dec.Skip()
		case xml.EndElement:
			return 0
		}
	}
}

func parseAddress(dec *xml.Decoder) (Address, bool) {
	var address Address
	for {
		tok, err := dec.Token()
		if err != nil {
			return address, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "identificatie":
				id, _ := strconv.ParseInt(textContent(dec), 10, 64)
				address.ID = AddressID(id)
			case "postcode":
				address.Postcode = ParsePostcode6(textContent(dec))
			case "status":
				address.Status = ParseNamingStatus(textContent(dec))
			case "huisnummer":
				n, _ := strconv.ParseUint(textContent(dec), 10, 32)
				address.House.Number = uint32(n)
			case "huisletter":
				address.House.Letter = strings.TrimSpace(textContent(dec))
			case "huisnummertoevoeging":
				address.House.Addition = strings.TrimSpace(textContent(dec))
			case "ligtAan":
				address.PublicSpaceIDs = parsePublicSpaceRefs(dec)
			case "ligtIn":
				address.SettlementID = parseSettlementRef(dec)
			case "voorkomen":
				address.StartDate, address.EndDate = parseValidityDates(dec)
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "Nummeraanduiding" {
				return address, address.ID != 0 && address.Postcode.Digits != 0
			}
		}
	}
}

func parsePublicSpace(dec *xml.Decoder) (PublicSpace, bool) {
	var space PublicSpace
	for {
		tok, err := dec.Token()
		if err != nil {
			return space, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "identificatie":
				id, _ := strconv.ParseInt(textContent(dec), 10, 64)
				space.ID = PublicSpaceID(id)
			case "status":
				space.Status = ParseNamingStatus(textContent(dec))
			case "ligtIn":
				space.SettlementID = parseSettlementRef(dec)
			case "voorkomen":
				space.StartDate, space.EndDate = parseValidityDates(dec)
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "OpenbareRuimte" {
				return space, space.ID != 0
			}
		}
	}
}

func parseAccommodation(dec *xml.Decoder) (Accommodation, bool) {
	var accommodation Accommodation
	for {
		tok, err := dec.Token()
		if err != nil {
			return accommodation, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "identificatie":
				id, _ := strconv.ParseInt(textContent(dec), 10, 64)
				accommodation.ID = AccommodationID(id)
			case "heeftAlsHoofdadres":
				// Don't skip: contains NummeraanduidingRef.
			case "NummeraanduidingRef":
				id, _ := strconv.ParseInt(textContent(dec), 10, 64)
				accommodation.AddressID = AddressID(id)
			case "gebruiksdoel":
				accommodation.Purposes |= ParseBuildingPurpose(textContent(dec))
			case "status":
				accommodation.Status = ParseAccommodationStatus(textContent(dec))
			case "voorkomen":
				accommodation.StartDate, accommodation.EndDate = parseValidityDates(dec)
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "Verblijfsobject" {
				return accommodation, accommodation.ID != 0
			}
		}
	}
}

func parseSettlement(dec *xml.Decoder) (Settlement, bool) {
	var settlement Settlement
	for {
		tok, err := dec.Token()
		if err != nil {
			return settlement, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "identificatie":
				id, _ := strconv.ParseInt(textContent(dec), 10, 32)
				settlement.ID = SettlementID(id)
			case "naam":
				settlement.Name = textContent(dec)
			case "status":
				settlement.Status = ParseSettlementStatus(textContent(dec))
			case "voorkomen":
				settlement.StartDate, settlement.EndDate = parseValidityDates(dec)
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "Woonplaats" {
				return settlement, settlement.ID != 0
			}
		}
	}
}

func parseSettlementMunicipality(dec *xml.Decoder) (SettlementMunicipalityRef, bool) {
	var relation SettlementMunicipalityRef
	for {
		tok, err := dec.Token()
		if err != nil {
			return relation, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "gerelateerdeWoonplaats":
				relation.SettlementID = SettlementID(parseInnerID(dec, "gerelateerdeWoonplaats"))
			case "gerelateerdeGemeente":
				relation.MunicipalityID = int32(parseInnerID(dec, "gerelateerdeGemeente"))
			case "tijdvakgeldigheid":
				relation.StartDate, relation.EndDate = parsePeriodDates(dec)
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "GemeenteWoonplaatsRelatie" {
				return relation, relation.SettlementID != 0 && relation.MunicipalityID != 0
			}
		}
	}
}

type parseResult struct {
	addresses              []Address
	publicSpaces           []PublicSpace
	accommodations         []Accommodation
	settlements            []Settlement
	settlementMunicipality []SettlementMunicipalityRef
}

func parseFile(path string, dataType DataType) (parseResult, error) {
	file, err := os.Open(path)
	if err != nil {
		return parseResult{}, fmt.Errorf("open %s: %w", path, err)
	}
	defer file.Close()

	dec := xml.NewDecoder(file)
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }

	var result parseResult
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return result, nil
		}
		if err != nil {
			return parseResult{}, fmt.Errorf("decode %s: %w", path, err)
		}
		startElement, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch dataType {
		case DataAddresses:
			if startElement.Name.Local == "Nummeraanduiding" {
				if v, ok := parseAddress(dec); ok {
					result.addresses = append(result.addresses, v)
				}
			}
		case DataPublicSpaces:
			if startElement.Name.Local == "OpenbareRuimte" {
				if v, ok := parsePublicSpace(dec); ok {
					result.publicSpaces = append(result.publicSpaces, v)
				}
			}
		case DataAccommodations:
			if startElement.Name.Local == "Verblijfsobject" {
				if v, ok := parseAccommodation(dec); ok {
					result.accommodations = append(result.accommodations, v)
				}
			}
		case DataSettlements:
			if startElement.Name.Local == "Woonplaats" {
				if v, ok := parseSettlement(dec); ok {
					result.settlements = append(result.settlements, v)
				}
			}
		case DataSettlementMunicipality:
			if startElement.Name.Local == "GemeenteWoonplaatsRelatie" {
				if v, ok := parseSettlementMunicipality(dec); ok {
					result.settlementMunicipality = append(result.settlementMunicipality, v)
				}
			}
		}
	}
}

// LoadDataType reads all XML files for one DataType from the BAG extract folder.
func LoadDataType(bagDir string, dataType DataType, extractDate BAGDate, progress ProgressFunc) (any, error) {
	folder := filepath.Join(bagDir, dataType.FolderPrefix()+extractDate.FolderSuffix())

	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, fmt.Errorf("readdir %s: %w", folder, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, filepath.Join(folder, e.Name()))
		}
	}

	total := len(files)
	if total == 0 {
		return nil, fmt.Errorf("no files in %s", folder)
	}
	var completedCount atomic.Int64

	if progress != nil {
		progress(0, total, "Parsing XML")
	}

	type indexedResult struct {
		res parseResult
		err error
	}

	resultsCh := make(chan indexedResult, total)
	semaphore := make(chan struct{}, runtime.NumCPU())
	var wg sync.WaitGroup

	for _, path := range files {
		wg.Add(1)
		semaphore <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-semaphore }()
			res, err := parseFile(path, dataType)
			resultsCh <- indexedResult{res, err}
			if err == nil && progress != nil {
				count := int(completedCount.Add(1))
				progress(count, total, "Parsing XML")
			}
		}()
	}
	go func() { wg.Wait(); close(resultsCh) }()

	var combined parseResult
	for fileResult := range resultsCh {
		if fileResult.err != nil {
			return nil, fileResult.err
		}
		combined.addresses = append(combined.addresses, fileResult.res.addresses...)
		combined.publicSpaces = append(combined.publicSpaces, fileResult.res.publicSpaces...)
		combined.accommodations = append(combined.accommodations, fileResult.res.accommodations...)
		combined.settlements = append(combined.settlements, fileResult.res.settlements...)
		combined.settlementMunicipality = append(combined.settlementMunicipality, fileResult.res.settlementMunicipality...)
	}

	switch dataType {
	case DataAddresses:
		return combined.addresses, nil
	case DataPublicSpaces:
		return combined.publicSpaces, nil
	case DataAccommodations:
		return combined.accommodations, nil
	case DataSettlements:
		return combined.settlements, nil
	case DataSettlementMunicipality:
		return combined.settlementMunicipality, nil
	}
	return nil, fmt.Errorf("unknown DataType %d", dataType)
}
