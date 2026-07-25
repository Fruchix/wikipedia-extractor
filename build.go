package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
)

func main() {
	lang := flag.String("lang", "en", "Wikipedia language code")
	dateFlag := flag.String("date", "latest", "Dump date")
	flag.Parse()

	actualDate := *dateFlag
	if actualDate == "latest" {
		actualDate = resolveLatestDate(*lang)
		fmt.Printf("Resolved 'latest' to snapshot version: %s\n", actualDate)
	}

	outDir := fmt.Sprintf("./graphs/%s/%s", *lang, actualDate)
	_ = os.MkdirAll(outDir, os.ModePerm)

	baseURL := fmt.Sprintf("https://dumps.wikimedia.org/%swiki/%s/%swiki-%s", *lang, actualDate, *lang, actualDate)
	
	fmt.Println("1. Parsing page dictionary (Pure Articles Only)...")
	titles, oldToNewMap := parsePages(baseURL + "-page.sql.gz")
	saveTitles(outDir+"/titles.txt", titles)
	fmt.Printf("   -> Extracted %d pure article pages.\n", len(titles))

	fmt.Println("2. Parsing link targets...")
	ltIdToNew := parseLinkTargets(baseURL+"-linktarget.sql.gz", titles)

	fmt.Println("3. Building article link graph...")
	tempFile := outDir + "/temp_edges.bin"
	edgeCount := parseLinks(baseURL+"-pagelinks.sql.gz", tempFile, oldToNewMap, ltIdToNew)
	fmt.Printf("   -> Extracted %d valid edges.\n", edgeCount)
	if edgeCount > 0 {
		buildCSR(outDir, tempFile, len(titles), edgeCount, false, "forward") 
		buildCSR(outDir, tempFile, len(titles), edgeCount, true, "backward")
	}
	_ = os.Remove(tempFile)

	fmt.Println("4. Integrating Taxonomy Categories...")
	resPath := outDir + "/category_resolution.json"
	catOffsetsPath := outDir + "/categories_offsets.bin"
	catEdgesPath := outDir + "/categories_edges.bin"

	_, errOff := os.Stat(catOffsetsPath)
	_, errEdge := os.Stat(catEdgesPath)

	if errOff == nil && errEdge == nil {
		fmt.Println("   -> Skipping: categories_offsets.bin and categories_edges.bin already exist.")
	} else if _, err := os.Stat(resPath); err == nil {
		catEdgeCount := parsePageCategories(baseURL+"-categorylinks.sql.gz", outDir+"/temp_cat.bin", oldToNewMap, resPath)
		fmt.Printf("   -> Extracted %d category edges.\n", catEdgeCount)
		if catEdgeCount > 0 {
			buildCSR(outDir, outDir+"/temp_cat.bin", len(titles), catEdgeCount, false, "categories")
		}
		_ = os.Remove(outDir + "/temp_cat.bin")
	} else {
		fmt.Println("   -> Skipping categories: category_resolution.json not found.")
	}

	if *dateFlag == "latest" {
		symlinkPath := fmt.Sprintf("./graphs/%s/latest", *lang)
		_ = os.Remove(symlinkPath) 
		err := os.Symlink(actualDate, symlinkPath)
		if err == nil {
			fmt.Printf("Symlink updated: %s -> %s\n", symlinkPath, actualDate)
		} else {
			fmt.Printf("Warning: Failed to create symlink: %v\n", err)
		}
	}

	fmt.Printf("\nSuccess! Graph generated in: %s\n", outDir)
}

func resolveLatestDate(lang string) string {
	url := fmt.Sprintf("https://dumps.wikimedia.org/%swiki/latest/%swiki-latest-md5sums.txt", lang, lang)
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "WikiGraphBuilder/13.0")
	
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		fmt.Printf("Failed to fetch md5sums from %s\n", url)
		os.Exit(1)
	}
	defer res.Body.Close()

	scanner := bufio.NewScanner(res.Body)
	re := regexp.MustCompile(fmt.Sprintf(`%swiki-(\d{8})-`, lang))
	for scanner.Scan() {
		match := re.FindStringSubmatch(scanner.Text())
		if len(match) > 1 {
			return match[1]
		}
	}
	fmt.Println("Could not resolve latest date from md5sums.")
	os.Exit(1)
	return ""
}

func getStream(url string) io.ReadCloser {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "WikiGraphBuilder/13.0")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 200 {
		fmt.Printf("Failed to pull stream from %s\n", url)
		os.Exit(1)
	}
	gzipStream, _ := gzip.NewReader(res.Body)
	return gzipStream
}

func extractDigits(b []byte) int {
	var res int
	found := false
	for _, char := range b {
		if char >= '0' && char <= '9' {
			res = res*10 + int(char-'0')
			found = true
		} else if found {
			break
		}
	}
	return res
}

func parsePages(url string) ([]string, map[int]int) {
	stream := getStream(url)
	defer stream.Close()
	type Page struct { id int; title string }
	var pages []Page
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 1024*1024*4), 1024*1024*4)
	
	re := regexp.MustCompile(`(?s)\((\d+),0,'((?:[^'\\]|\\.)*)',0,`)

	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("INSERT INTO")) { continue }
		for _, m := range re.FindAllSubmatch(line, -1) {
			id, _ := strconv.Atoi(string(m[1]))
			pages = append(pages, Page{id: id, title: string(m[2])})
		}
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].title < pages[j].title })
	
	titles := make([]string, len(pages))
	oldToNewMap := make(map[int]int, len(pages))
	for idx, p := range pages {
		titles[idx] = p.title
		oldToNewMap[p.id] = idx
	}
	return titles, oldToNewMap
}

func parseLinkTargets(url string, titles []string) map[int]int {
	stream := getStream(url)
	defer stream.Close()
	ltIdToNew := make(map[int]int)
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 1024*1024*4), 1024*1024*4)
	re := regexp.MustCompile(`(?s)\((\d+),0,'((?:[^'\\]|\\.)*)'`)

	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("INSERT INTO")) { continue }
		for _, m := range re.FindAllSubmatch(line, -1) {
			ltId, _ := strconv.Atoi(string(m[1]))
			targetTitle := string(m[2])
			v := sort.SearchStrings(titles, targetTitle)
			if v < len(titles) && titles[v] == targetTitle {
				ltIdToNew[ltId] = v
			}
		}
	}
	return ltIdToNew
}

func parseLinks(url string, tempFile string, oldToNew map[int]int, ltIdToNew map[int]int) int {
	stream := getStream(url)
	defer stream.Close()
	out, _ := os.Create(tempFile)
	defer out.Close()
	writer := bufio.NewWriterSize(out, 1024*1024*16)
	defer writer.Flush()
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 1024*1024*4), 1024*1024*4)
	re := regexp.MustCompile(`\(([0-9]+),0,([0-9]+)\)`)
	edgeCount := 0
	var edgeBytes [8]byte

	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("INSERT INTO")) { continue }
		for _, m := range re.FindAllSubmatch(line, -1) {
			oldFromId, _ := strconv.Atoi(string(m[1]))
			u, okU := oldToNew[oldFromId]
			targetId, _ := strconv.Atoi(string(m[2]))
			v, okV := ltIdToNew[targetId]
			if okU && okV {
				binary.LittleEndian.PutUint32(edgeBytes[0:4], uint32(u))
				binary.LittleEndian.PutUint32(edgeBytes[4:8], uint32(v))
				writer.Write(edgeBytes[:])
				edgeCount++
			}
		}
	}
	return edgeCount
}

func parsePageCategories(url string, tempFile string, oldToNew map[int]int, resPath string) int {
	file, _ := os.Open(resPath)
	var resolutionStrKeys map[string][]int
	json.NewDecoder(file).Decode(&resolutionStrKeys)
	file.Close()

	resolution := make(map[int][]int)
	for k, v := range resolutionStrKeys {
		id, _ := strconv.Atoi(k)
		resolution[id] = v
	}

	stream := getStream(url)
	defer stream.Close()
	out, _ := os.Create(tempFile)
	defer out.Close()
	writer := bufio.NewWriterSize(out, 1024*1024*16)
	defer writer.Flush()

	scanner := bufio.NewScanner(stream)
	buf := make([]byte, 1024*1024*64) 
	scanner.Buffer(buf, len(buf))
	
	edgeCount := 0
	var edgeBytes [8]byte

	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.HasPrefix(line, []byte("INSERT INTO")) { continue }
		
		idx := bytes.Index(line, []byte(" VALUES "))
		if idx == -1 { continue }
		tupleData := line[idx+8:]

		inString := false
		escaped := false
		tupleStart := 0
		
		for i := 0; i < len(tupleData); i++ {
			c := tupleData[i]
			if escaped { escaped = false; continue }
			if c == '\\' { escaped = true; continue }
			if c == '\'' { inString = !inString; continue }
			
			if !inString && c == ')' && i+2 < len(tupleData) && tupleData[i+1] == ',' && tupleData[i+2] == '(' {
				tuple := tupleData[tupleStart:i]
				if bytes.Contains(tuple, []byte("'page'")) {
					processTuplePage(tuple, oldToNew, resolution, writer, &edgeBytes, &edgeCount)
				}
				tupleStart = i + 3
				i += 2
			}
		}
		
		if tupleStart < len(tupleData) {
			tuple := tupleData[tupleStart:]
			if bytes.Contains(tuple, []byte("'page'")) {
				processTuplePage(tuple, oldToNew, resolution, writer, &edgeBytes, &edgeCount)
			}
		}
	}
	return edgeCount
}

func processTuplePage(tuple []byte, oldToNew map[int]int, resolution map[int][]int, writer *bufio.Writer, edgeBytes *[8]byte, edgeCount *int) {
	tuple = bytes.TrimPrefix(tuple, []byte("("))
	tuple = bytes.TrimSuffix(tuple, []byte(");"))
	tuple = bytes.TrimSuffix(tuple, []byte(")"))

	firstComma := bytes.IndexByte(tuple, ',')
	if firstComma == -1 { return }
	articlePageId := extractDigits(tuple[:firstComma])
	
	lastComma := bytes.LastIndexByte(tuple, ',')
	if lastComma == -1 || lastComma == firstComma { return }
	catId := extractDigits(tuple[lastComma+1:])
	
	if articlePageId != 0 && catId != 0 {
		newPageId, exists := oldToNew[articlePageId]
		if !exists { return }
		
		if bucketIds, matched := resolution[catId]; matched {
			for _, bucketId := range bucketIds {
				binary.LittleEndian.PutUint32(edgeBytes[0:4], uint32(newPageId))
				binary.LittleEndian.PutUint32(edgeBytes[4:8], uint32(bucketId))
				writer.Write(edgeBytes[:])
				*edgeCount++
			}
		}
	}
}

func buildCSR(outDir string, tempFile string, nodeCount int, edgeCount int, reverse bool, prefix string) {
	in, _ := os.Open(tempFile)
	defer in.Close()
	reader := bufio.NewReaderSize(in, 1024*1024*16)
	degrees := make([]uint32, nodeCount)
	var edgeBuf [8]byte

	for {
		_, err := io.ReadFull(reader, edgeBuf[:])
		if err == io.EOF { break }
		u := binary.LittleEndian.Uint32(edgeBuf[0:4])
		v := binary.LittleEndian.Uint32(edgeBuf[4:8])
		if reverse { degrees[v]++ } else { degrees[u]++ }
	}

	offsets := make([]uint32, nodeCount+1)
	currentOffsets := make([]uint32, nodeCount+1)
	for i := 0; i < nodeCount; i++ {
		offsets[i+1] = offsets[i] + degrees[i]
		currentOffsets[i+1] = offsets[i+1]
	}

	edges := make([]uint32, edgeCount)
	in.Seek(0, 0)
	reader.Reset(in)

	for {
		_, err := io.ReadFull(reader, edgeBuf[:])
		if err == io.EOF { break }
		u := binary.LittleEndian.Uint32(edgeBuf[0:4])
		v := binary.LittleEndian.Uint32(edgeBuf[4:8])
		src, dst := u, v
		if reverse { src, dst = v, u }
		head := offsets[src] + (degrees[src] - (currentOffsets[src+1] - offsets[src]))
		edges[head] = dst
		currentOffsets[src+1]--
	}

	for i := 0; i < nodeCount; i++ {
		start, end := offsets[i], offsets[i+1]
		if start < end {
			sort.Slice(edges[start:end], func(a, b int) bool {
				return edges[start+uint32(a)] < edges[start+uint32(b)]
			})
		}
	}

	writeBinary(fmt.Sprintf("%s/%s_offsets.bin", outDir, prefix), offsets)
	writeBinary(fmt.Sprintf("%s/%s_edges.bin", outDir, prefix), edges)
}

func saveTitles(path string, titles []string) {
	f, _ := os.Create(path)
	defer f.Close()
	w := bufio.NewWriter(f)
	for _, t := range titles { w.WriteString(t + "\n") }
	w.Flush()
}

func writeBinary(path string, data interface{}) {
	f, _ := os.Create(path)
	defer f.Close()
	binary.Write(f, binary.LittleEndian, data)
}
