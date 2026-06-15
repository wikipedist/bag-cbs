package cbsextract

import (
	"archive/zip"
	"database/sql"
	"encoding/binary"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"bag/util"
	xlsreader "github.com/shakinm/xlsReader/xls"
	"github.com/shakinm/xlsReader/xls/structure"
	"github.com/xuri/excelize/v2"
	_ "modernc.org/sqlite"
)

func parseFloatInt(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	value, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int(value)
}

func cellInt(row []string, col int) int {
	if col < 0 || col >= len(row) {
		return 0
	}
	return parseFloatInt(row[col])
}

func xlsCellInt(cols []structure.CellData, col int) int {
	if col < 0 || col >= len(cols) {
		return 0
	}
	return parseFloatInt(cols[col].GetString())
}

// neighborhoodStatsColumns returns column indices for the four stats columns.
// Area column names differ across years: older files use a_opp_l/a_opp_w, 2018+ use a_lan_ha/a_wat_ha.
func neighborhoodStatsColumns(header []string) (codeColumn, residentsColumn, landColumn, waterColumn, wozColumn int) {
	codeColumn = util.ColIndex(header, "gwb_code_8")
	residentsColumn = util.ColIndex(header, "a_inw")
	landColumn = util.ColIndex(header, "a_opp_l")
	if landColumn < 0 {
		landColumn = util.ColIndex(header, "a_lan_ha")
	}
	waterColumn = util.ColIndex(header, "a_opp_w")
	if waterColumn < 0 {
		waterColumn = util.ColIndex(header, "a_wat_ha")
	}
	wozColumn = util.ColIndex(header, "g_wozbag")
	if wozColumn < 0 {
		wozColumn = util.ColIndex(header, "g_woz")
	}
	return
}

func readSQLitePostcodes(path, query string) (PostcodeResidentsMap, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer db.Close()

	rows, err := db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", path, err)
	}
	defer rows.Close()

	result := make(PostcodeResidentsMap)
	for rows.Next() {
		var postcode string
		var residents sql.NullInt64
		if err := rows.Scan(&postcode, &residents); err != nil {
			continue
		}
		residentCount := 0
		if residents.Valid && residents.Int64 > 0 {
			residentCount = int(residents.Int64)
		}
		result[CBSPostcode(strings.TrimSpace(postcode))] = residentCount
	}
	return result, rows.Err()
}

const dbfDeletedRecord = 0x2A // '*' marks a deleted record in the DBF format

func parseDBF(r io.Reader, column string) (PostcodeResidentsMap, error) {
	header := make([]byte, 32)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, fmt.Errorf("DBF header: %w", err)
	}
	numRecords := int(binary.LittleEndian.Uint32(header[4:8]))
	headerSize := int(binary.LittleEndian.Uint16(header[8:10]))
	recordSize := int(binary.LittleEndian.Uint16(header[10:12]))

	numFields := (headerSize - 32 - 1) / 32
	fieldsRaw := make([]byte, numFields*32)
	if _, err := io.ReadFull(r, fieldsRaw); err != nil {
		return nil, fmt.Errorf("DBF field descriptors: %w", err)
	}
	// Skip remaining header bytes (terminator + padding).
	remaining := headerSize - 32 - numFields*32
	if remaining > 0 {
		if _, err := io.ReadFull(r, make([]byte, remaining)); err != nil {
			return nil, fmt.Errorf("DBF header padding: %w", err)
		}
	}

	type field struct {
		name string
		len  int
	}
	fields := make([]field, numFields)
	for i := 0; i < numFields; i++ {
		off := i * 32
		rawName := fieldsRaw[off : off+11]
		end := 0
		for end < 11 && rawName[end] != 0 {
			end++
		}
		fields[i] = field{
			name: string(rawName[:end]),
			len:  int(fieldsRaw[off+16]),
		}
	}

	// The first field is always the postcode; find the target column.
	codeLen := fields[0].len
	valueOffset, valueLen := -1, 0
	pos := 1 // byte 0 of each record is the deletion flag
	for _, field := range fields {
		if field.name == column {
			valueOffset = pos
			valueLen = field.len
		}
		pos += field.len
	}
	if valueOffset < 0 {
		return nil, fmt.Errorf("column %q not found in DBF", column)
	}

	result := make(PostcodeResidentsMap, numRecords)
	record := make([]byte, recordSize)
	for i := 0; i < numRecords; i++ {
		if _, err := io.ReadFull(r, record); err != nil {
			break
		}
		if record[0] == dbfDeletedRecord {
			continue
		}
		code := strings.TrimSpace(string(record[1 : 1+codeLen]))
		valStr := strings.TrimSpace(string(record[valueOffset : valueOffset+valueLen]))
		if code == "" || valStr == "" {
			continue
		}
		f, err := strconv.ParseFloat(valStr, 64)
		if err != nil {
			continue
		}
		n := int(f)
		if n < 0 {
			n = 0
		}
		result[CBSPostcode(code)] = n
	}
	return result, nil
}

func readDBFFromZip(zipPath, column string) (PostcodeResidentsMap, error) {
	zipReader, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer zipReader.Close()

	var dbfFile *zip.File
	for _, file := range zipReader.File {
		if strings.HasSuffix(strings.ToUpper(file.Name), ".DBF") {
			dbfFile = file
			break
		}
	}
	if dbfFile == nil {
		return nil, fmt.Errorf("no .DBF found in %s", zipPath)
	}

	entryReader, err := dbfFile.Open()
	if err != nil {
		return nil, err
	}
	defer entryReader.Close()

	return parseDBF(entryReader, column)
}

// ReadPostcodeResidents reads residents per postcode from a file.
// If the file ends in ".zip" the embedded DBF is parsed; otherwise a SQLite query is executed.
func ReadPostcodeResidents(file, query string) (PostcodeResidentsMap, error) {
	if strings.HasSuffix(strings.ToLower(file), ".zip") {
		return readDBFFromZip(file, query)
	}
	return readSQLitePostcodes(file, query)
}

func readNeighborhoodStatsXLSX(path string) (AreaCodeStatsMap, error) {
	workbook, err := excelize.OpenFile(path, excelize.Options{RawCellValue: true})
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer workbook.Close()

	sheetName := workbook.GetSheetName(0)
	rows, err := workbook.GetRows(sheetName)
	if err != nil {
		return nil, fmt.Errorf("get rows %s: %w", path, err)
	}
	if len(rows) == 0 {
		return AreaCodeStatsMap{}, nil
	}

	header := rows[0]
	codeColumn, residentsColumn, landColumn, waterColumn, wozColumn := neighborhoodStatsColumns(header)
	if codeColumn < 0 {
		return nil, fmt.Errorf("column gwb_code_8 not found in %s", path)
	}

	result := make(AreaCodeStatsMap, len(rows)-1)
	for _, row := range rows[1:] {
		if codeColumn >= len(row) || row[codeColumn] == "" {
			continue
		}
		code := CBSAreaCode(strings.TrimSpace(row[codeColumn]))
		woz := cellInt(row, wozColumn)
		if woz < 0 {
			woz = 0
		}
		result[code] = CBSAreaStats{
			Residents:         cellInt(row, residentsColumn),
			AreaLandHectares:  cellInt(row, landColumn),
			AreaWaterHectares: cellInt(row, waterColumn),
			AvgHomeValueWOZ:   woz,
		}
	}
	return result, nil
}

func readNeighborhoodStatsXLS(path string) (AreaCodeStatsMap, error) {
	workbook, err := xlsreader.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	sheet, err := workbook.GetSheet(0)
	if err != nil {
		return nil, fmt.Errorf("get sheet %s: %w", path, err)
	}

	row0, _ := sheet.GetRow(0)
	var header []string
	for _, cell := range row0.GetCols() {
		header = append(header, cell.GetString())
	}

	codeColumn, residentsColumn, landColumn, waterColumn, wozColumn := neighborhoodStatsColumns(header)
	if codeColumn < 0 {
		return nil, fmt.Errorf("column gwb_code_8 not found in %s", path)
	}

	rowCount := sheet.GetNumberRows()
	result := make(AreaCodeStatsMap, rowCount)
	for i := 1; i < rowCount; i++ {
		row, err := sheet.GetRow(i)
		if err != nil {
			continue
		}
		cols := row.GetCols()
		if codeColumn >= len(cols) {
			continue
		}
		code := strings.TrimSpace(cols[codeColumn].GetString())
		if code == "" {
			continue
		}
		woz := xlsCellInt(cols, wozColumn)
		if woz < 0 {
			woz = 0
		}
		result[CBSAreaCode(code)] = CBSAreaStats{
			Residents:         xlsCellInt(cols, residentsColumn),
			AreaLandHectares:  xlsCellInt(cols, landColumn),
			AreaWaterHectares: xlsCellInt(cols, waterColumn),
			AvgHomeValueWOZ:   woz,
		}
	}
	return result, nil
}

// ReadNeighborhoodStatsXLSX reads area-code stats from a Kerncijfers Wijk en Buurtkaart file.
// Supports both .xlsx and .xls formats.
func ReadNeighborhoodStatsXLSX(path string) (AreaCodeStatsMap, error) {
	if strings.HasSuffix(strings.ToLower(path), ".xls") {
		return readNeighborhoodStatsXLS(path)
	}
	return readNeighborhoodStatsXLSX(path)
}

func parsePC6Addresses(r io.Reader, delimiter string, cbsCodeColumn int) (PC6AddressMap, error) {
	csvReader := csv.NewReader(r)
	if len(delimiter) > 0 {
		csvReader.Comma = rune(delimiter[0])
	}
	csvReader.LazyQuotes = true
	_, _ = csvReader.Read() // skip header

	result := make(PC6AddressMap)
	for {
		row, err := csvReader.Read()
		if err != nil {
			break
		}
		if len(row) < 2 || len(row) <= cbsCodeColumn || row[0] == "" {
			continue
		}
		houseNumberStr := strings.TrimSpace(strings.ReplaceAll(row[1], ",", "."))
		houseNumber, err := strconv.Atoi(houseNumberStr)
		if err != nil {
			// Some files use "123.0" float format for house numbers.
			floatValue, parseErr := strconv.ParseFloat(houseNumberStr, 64)
			if parseErr != nil {
				continue
			}
			houseNumber = int(floatValue)
		}
		rawCode := strings.TrimSpace(row[cbsCodeColumn])
		// Some files have comma-separated codes; take the first.
		rawCode = strings.Split(rawCode, ",")[0]
		// Left-pad to 8 digits.
		if len(rawCode) < 8 {
			rawCode = strings.Repeat("0", 8-len(rawCode)) + rawCode
		}
		key := CBSAddressKey{Postcode: CBSPostcode(strings.TrimSpace(row[0])), HouseNumber: houseNumber}
		result[key] = CBSAreaCode(rawCode)
	}
	return result, nil
}

func loadPC6AddressesFromZip(zipPath, member, delimiter string, cbsCodeColumn int) (PC6AddressMap, error) {
	zipReader, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer zipReader.Close()

	var memberFile *zip.File
	for _, file := range zipReader.File {
		if file.Name == member {
			memberFile = file
			break
		}
	}
	if memberFile == nil {
		return nil, fmt.Errorf("%q not found in %s", member, zipPath)
	}
	memberReader, err := memberFile.Open()
	if err != nil {
		return nil, err
	}
	defer memberReader.Close()
	return parsePC6Addresses(memberReader, delimiter, cbsCodeColumn)
}

// LoadPC6Addresses loads the CBS PC6→buurt-code address mapping for a given year.
func LoadPC6Addresses(year int, files map[int]AddressFileDataset, baseDir string) (PC6AddressMap, error) {
	fileConfig, ok := files[year]
	if !ok {
		return nil, fmt.Errorf("no address file configured for year %d", year)
	}
	path := filepath.Join(baseDir, fileConfig.File)

	if fileConfig.ZipMember != "" {
		return loadPC6AddressesFromZip(path, fileConfig.ZipMember, fileConfig.Delimiter, fileConfig.CBSCodeColumn)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return parsePC6Addresses(file, fileConfig.Delimiter, fileConfig.CBSCodeColumn)
}
