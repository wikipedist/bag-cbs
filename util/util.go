package util

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ParseYears parses year arguments, supporting ranges like "2020-2024".
// Malformed entries (non-integer, reversed range) are silently skipped.
func ParseYears(args []string) []int {
	var result []int
	for _, arg := range args {
		if dashIndex := strings.Index(arg, "-"); dashIndex > 0 {
			start, errStart := strconv.Atoi(arg[:dashIndex])
			end, errEnd := strconv.Atoi(arg[dashIndex+1:])
			if errStart != nil || errEnd != nil || end < start {
				continue
			}
			for y := start; y <= end; y++ {
				result = append(result, y)
			}
		} else if y, err := strconv.Atoi(arg); err == nil {
			result = append(result, y)
		}
	}
	return result
}

// ParseIntList parses a comma-separated list of integers.
func ParseIntList(s string) []int {
	var result []int
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if n, err := strconv.Atoi(part); err == nil {
			result = append(result, n)
		}
	}
	return result
}

// JoinInts formats a slice of ints as a comma-separated string.
func JoinInts(nums []int) string {
	strs := make([]string, len(nums))
	for i, n := range nums {
		strs[i] = strconv.Itoa(n)
	}
	return strings.Join(strs, ", ")
}

// FmtFloat1 formats a float with 1 decimal place.
func FmtFloat1(value float64) string {
	return strconv.FormatFloat(value, 'f', 1, 64)
}

// ColIndex returns the index of name in header, or -1 if not found.
func ColIndex(header []string, name string) int {
	for i, h := range header {
		if h == name {
			return i
		}
	}
	return -1
}

// WriteCSV creates the file at path (and any missing parent directories),
// passes a csv.Writer to fn, then flushes and returns any write error.
func WriteCSV(path string, fn func(w *csv.Writer)) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	w := csv.NewWriter(file)
	fn(w)
	w.Flush()
	return w.Error()
}
