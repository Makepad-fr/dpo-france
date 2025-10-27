package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// removeAccents strips diacritics (é→e, ç→c, etc.)
func removeAccents(s string) string {
	t := norm.NFD.String(s)
	b := make([]rune, 0, len(t))
	for _, r := range t {
		if unicode.Is(unicode.Mn, r) { // skip marks
			continue
		}
		b = append(b, r)
	}
	return string(b)
}

// normalizeCity uppercases, strips accents, squeezes spaces, standardizes Saint/Sainte
func normalizeCity(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ToUpper(s)
	s = removeAccents(s)
	spaceRe := regexp.MustCompile(`\s+`)
	s = spaceRe.ReplaceAllString(s, " ")
	// normalize common variants
	r := strings.NewReplacer(
		" SAINT ", " ST ",
		" SAINTE ", " STE ",
		"-SAINT-", "-ST-",
		"-SAINTE-", "-STE-",
	)
	return r.Replace(s)
}

type communesRow struct {
	CodeINSEE  string
	Name       string
	PostalCode string
}

type dpoContact struct {
	Name    string // organization name (for tie-breaks)
	Email   string
	URL     string
	Phone   string
	Address string
	CP      string
	City    string
	Country string
	Other   string
}

func mustOpen(path string) *os.File {
	f, err := os.Open(path)
	if err != nil {
		log.Fatalf("open %s: %v", path, err)
	}
	return f
}

func indexByHeader(headers []string) map[string]int {
	idx := make(map[string]int, len(headers))
	for i, h := range headers {
		idx[strings.TrimSpace(h)] = i
	}
	return idx
}

func ensureDirFor(path string) {
	dir := filepath.Dir(path)
	if dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("mkdir %s: %v", dir, err)
		}
	}
}

func main() {
	var (
		communesCSV = flag.String("communes", "communes-france-2025.csv", "Communes CSV (comma-separated)")
		dpoCSV      = flag.String("dpo", "dpo.csv", "CNIL DPO CSV (semicolon-separated)")
		outAll      = flag.String("out-all", "out/mairies_all_with_flag.csv", "All communes with has_dpo column + contacts")
		outYes      = flag.String("out-yes", "out/mairies_with_dpo_only.csv", "Only communes with a DPO (+ contacts)")
		outNo       = flag.String("out-no", "out/mairies_without_dpo_only.csv", "Only communes without a DPO")
	)
	flag.Parse()

	// --- Load communes (ground truth) ---
	cf := mustOpen(*communesCSV)
	defer cf.Close()

	cr := csv.NewReader(cf) // comma-separated
	cr.FieldsPerRecord = -1
	commHeaders, err := cr.Read()
	if err != nil {
		log.Fatalf("read communes header: %v", err)
	}
	commIdx := indexByHeader(commHeaders)

	// Find expected columns (be flexible with names)
	colINSEE := ""
	for _, k := range []string{"code_insee", "Code INSEE", "codeINSEE"} {
		if _, ok := commIdx[k]; ok {
			colINSEE = k
			break
		}
	}
	if colINSEE == "" {
		log.Fatalf("could not find INSEE code column in %s", *communesCSV)
	}
	colName := ""
	for _, k := range []string{"nom_standard", "Nom", "nom_commune", "nom"} {
		if _, ok := commIdx[k]; ok {
			colName = k
			break
		}
	}
	if colName == "" {
		log.Fatalf("could not find commune name column in %s", *communesCSV)
	}
	colCP := ""
	for _, k := range []string{"code_postal", "Code postal", "cp", "codePostal"} {
		if _, ok := commIdx[k]; ok {
			colCP = k
			break
		}
	}
	if colCP == "" {
		log.Fatalf("could not find postal code column in %s", *communesCSV)
	}

	var communes []communesRow
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatalf("read communes row: %v", err)
		}
		communes = append(communes, communesRow{
			CodeINSEE:  strings.TrimSpace(rec[commIdx[colINSEE]]),
			Name:       strings.TrimSpace(rec[commIdx[colName]]),
			PostalCode: strings.TrimSpace(rec[commIdx[colCP]]),
		})
	}

	// --- Load DPOs (semicolon-separated, lenient) ---
	df := mustOpen(*dpoCSV)
	defer df.Close()

	// Read whole file and normalize curly quotes that sometimes break CSV quoting
	raw, err := io.ReadAll(df)
	if err != nil {
		log.Fatalf("read dpo file: %v", err)
	}
	repl := strings.NewReplacer("“", `"`, "”", `"`, "«", `"`, "»", `"`, "’", "'", "‚", "'")
	fixed := repl.Replace(string(raw))

	dr := csv.NewReader(strings.NewReader(fixed))
	dr.Comma = ';'
	dr.FieldsPerRecord = -1    // allow variable columns
	dr.LazyQuotes = true       // tolerate bad/missing quotes
	dr.TrimLeadingSpace = true // be forgiving on spaces

	dpoHeaders, err := dr.Read()
	if err != nil {
		log.Fatalf("read dpo header: %v", err)
	}
	dpoIdx := indexByHeader(dpoHeaders)

	// Header variants (with/without accents)
	nameCols := []string{
		"Nom organisme désignant", "Nom organisme designant",
		"Nom organisme désigné", "Nom organisme designe",
	}
	cityCols := []string{
		"Ville organisme désignant", "Ville organisme designant",
		"Ville organisme désigné", "Ville organisme designe",
	}
	cpCols := []string{
		"Code postal organisme désignant", "Code postal organisme designant",
		"Code postal organisme désigné", "Code postal organisme designe",
	}
	emailCols := []string{"Moyen contact DPO email", "Moyen contact DPO e-mail", "Moyen contact DPO courriel"}
	urlCols := []string{"Moyen contact DPO url", "Moyen contact DPO URL"}
	phoneCols := []string{"Moyen contact DPO téléphone", "Moyen contact DPO telephone", "Moyen contact DPO tel"}
	addrCols := []string{"Moyen contact DPO adresse postale", "Moyen contact DPO adresse"}
	addrCPCols := []string{"Moyen contact DPO code postal"}
	addrCityCols := []string{"Moyen contact DPO ville"}
	addrCountryCols := []string{"Moyen contact DPO pays"}
	otherCols := []string{"Moyen contact DPO autre"}

	getFirst := func(idx map[string]int, keys []string, rec []string) string {
		for _, k := range keys {
			if i, ok := idx[k]; ok && i < len(rec) {
				return rec[i]
			}
		}
		return ""
	}

	// Build map: (cityNorm|cp) -> dpoContact
	dpoContacts := make(map[string]dpoContact, 200000)

	preferMairie := func(name string) bool {
		n := strings.ToUpper(removeAccents(name))
		return strings.Contains(n, "MAIRIE") || strings.Contains(n, "COMMUNE")
	}

	for {
		rec, err := dr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Printf("skip malformed DPO row: %v", err)
			continue
		}

		city := normalizeCity(getFirst(dpoIdx, cityCols, rec))
		cp := strings.TrimSpace(getFirst(dpoIdx, cpCols, rec))
		org := strings.TrimSpace(getFirst(dpoIdx, nameCols, rec))
		if city == "" || cp == "" || org == "" {
			continue
		}

		key := city + "|" + cp
		info := dpoContact{
			Name:    org,
			Email:   strings.TrimSpace(getFirst(dpoIdx, emailCols, rec)),
			URL:     strings.TrimSpace(getFirst(dpoIdx, urlCols, rec)),
			Phone:   strings.TrimSpace(getFirst(dpoIdx, phoneCols, rec)),
			Address: strings.TrimSpace(getFirst(dpoIdx, addrCols, rec)),
			CP:      strings.TrimSpace(getFirst(dpoIdx, addrCPCols, rec)),
			City:    strings.TrimSpace(getFirst(dpoIdx, addrCityCols, rec)),
			Country: strings.TrimSpace(getFirst(dpoIdx, addrCountryCols, rec)),
			Other:   strings.TrimSpace(getFirst(dpoIdx, otherCols, rec)),
		}

		// If multiple rows for same (city|cp), prefer the one that clearly looks like a mairie/commune.
		if existing, ok := dpoContacts[key]; ok {
			if preferMairie(info.Name) && !preferMairie(existing.Name) {
				dpoContacts[key] = info
			}
			// else keep the first
		} else {
			dpoContacts[key] = info
		}
	}

	// --- Prepare outputs ---
	ensureDirFor(*outAll)
	ensureDirFor(*outYes)
	ensureDirFor(*outNo)

	allF, err := os.Create(*outAll)
	if err != nil {
		log.Fatalf("create output (all): %v", err)
	}
	defer allF.Close()
	allW := csv.NewWriter(allF)
	defer allW.Flush()
	_ = allW.Write([]string{
		"code_insee", "commune_name", "postal_code", "city_key", "has_dpo",
		"dpo_email", "dpo_url", "dpo_phone", "dpo_address", "dpo_cp", "dpo_city", "dpo_country", "dpo_other",
	})

	yesF, err := os.Create(*outYes)
	if err != nil {
		log.Fatalf("create output (yes): %v", err)
	}
	defer yesF.Close()
	yesW := csv.NewWriter(yesF)
	defer yesW.Flush()
	_ = yesW.Write([]string{
		"code_insee", "commune_name", "postal_code", "city_key",
		"dpo_email", "dpo_url", "dpo_phone", "dpo_address", "dpo_cp", "dpo_city", "dpo_country", "dpo_other",
	})

	noF, err := os.Create(*outNo)
	if err != nil {
		log.Fatalf("create output (no): %v", err)
	}
	defer noF.Close()
	noW := csv.NewWriter(noF)
	defer noW.Flush()
	_ = noW.Write([]string{"code_insee", "commune_name", "postal_code", "city_key"})

	// --- Compare & write ---
	withDPO := 0
	withoutDPO := 0
	for _, c := range communes {
		cityNorm := normalizeCity(c.Name)
		key := cityNorm + "|" + strings.TrimSpace(c.PostalCode)

		if info, ok := dpoContacts[key]; ok {
			withDPO++
			_ = allW.Write([]string{
				c.CodeINSEE, c.Name, c.PostalCode, key, "yes",
				info.Email, info.URL, info.Phone, info.Address, info.CP, info.City, info.Country, info.Other,
			})
			_ = yesW.Write([]string{
				c.CodeINSEE, c.Name, c.PostalCode, key,
				info.Email, info.URL, info.Phone, info.Address, info.CP, info.City, info.Country, info.Other,
			})
		} else {
			withoutDPO++
			_ = allW.Write([]string{
				c.CodeINSEE, c.Name, c.PostalCode, key, "no",
				"", "", "", "", "", "", "", "",
			})
			_ = noW.Write([]string{c.CodeINSEE, c.Name, c.PostalCode, key})
		}
	}

	allW.Flush()
	if err := allW.Error(); err != nil {
		log.Fatalf("write all csv: %v", err)
	}
	yesW.Flush()
	if err := yesW.Error(); err != nil {
		log.Fatalf("write yes csv: %v", err)
	}
	noW.Flush()
	if err := noW.Error(); err != nil {
		log.Fatalf("write no csv: %v", err)
	}

	fmt.Printf("✅ Done.\n")
	fmt.Printf("All (with flag + contacts): %s\n", *outAll)
	fmt.Printf("Only YES (+ contacts)     : %s\n", *outYes)
	fmt.Printf("Only NO                   : %s\n", *outNo)
	fmt.Printf("Total communes            : %d\n", len(communes))
	fmt.Printf("With DPO                  : %d\n", withDPO)
	fmt.Printf("Without DPO               : %d (by city+CP match)\n", withoutDPO)
}
