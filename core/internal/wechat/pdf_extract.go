package wechat

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Bounded, pure-Go stdlib PDF text extraction. Every parser loop has strictly
// monotone progress, shares the per-file step/byte budgets below, and checks
// ctx.Err() periodically so poison-pill PDFs can never hang or exhaust memory.
const (
	maxPDFObjects       = 4096
	maxPDFDepth         = 32
	maxPDFValueDepth    = 64
	maxPDFTokenSteps    = 200_000
	maxPDFObjStm        = 16
	maxPDFDictEntries   = 1024
	maxPDFArrayEntries  = 4096
	maxPDFNodes         = 4096
	maxPDFRanges        = 64
	maxCMapRangeEntries = 2048
	maxCMapTotalEntries = 16384
	maxPDFLiteralBytes  = 256 * 1024
	maxPDFContentString = 64 * 1024
	maxPDFFonts         = 64
)

var (
	errPDFInvalid = errors.New("pdf: invalid token")
	errPDFStopped = errors.New("pdf: step budget exceeded")
)

type pdfName string
type pdfRef struct {
	num int
	gen int
}
type pdfDict map[string]any
type pdfArray []any

type pdfStreamObj struct {
	dict  pdfDict
	start int
	pos   int
}

type pdfObjEntry struct {
	value any
	pos   int
}

type pdfDoc struct {
	ctx         context.Context
	data        []byte
	steps       int
	streams     int
	budgetBytes int
	objects     map[int]pdfObjEntry
	cmapCache   map[int]*pdfCMap
}

func (d *pdfDoc) tick() error {
	d.steps++
	if d.steps > maxPDFTokenSteps {
		return errPDFStopped
	}
	if d.steps&0x7f == 0 {
		if err := d.ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func pdfIsCtxErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func pdfIsAbort(err error) bool {
	return pdfIsCtxErr(err) || errors.Is(err, errPDFStopped)
}

func isPDFWhitespace(c byte) bool {
	return c == 0 || c == 9 || c == 10 || c == 12 || c == 13 || c == 32
}

func isPDFLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isPDFNumberChar(c byte) bool {
	return (c >= '0' && c <= '9') || c == '.' || c == '+' || c == '-'
}

func isIntToken(tok string) bool {
	if tok == "" {
		return false
	}
	i := 0
	if tok[0] == '+' || tok[0] == '-' {
		i = 1
	}
	if i >= len(tok) {
		return false
	}
	for ; i < len(tok); i++ {
		if tok[i] < '0' || tok[i] > '9' {
			return false
		}
	}
	return true
}

// ---- pdfParser: bounded recursive-descent parser for PDF objects ----

type pdfParser struct {
	doc   *pdfDoc
	data  []byte
	pos   int
	limit int
}

func (p *pdfParser) skipWS() error {
	iter := 0
	for p.pos < p.limit {
		c := p.data[p.pos]
		if isPDFWhitespace(c) {
			p.pos++
			iter++
			if iter&0x7f == 0 {
				if err := p.doc.tick(); err != nil {
					return err
				}
			}
			continue
		}
		if c == '%' {
			for p.pos < p.limit && p.data[p.pos] != '\n' && p.data[p.pos] != '\r' {
				p.pos++
				iter++
				if iter&0x7f == 0 {
					if err := p.doc.tick(); err != nil {
						return err
					}
				}
			}
			continue
		}
		break
	}
	return nil
}

func (p *pdfParser) parseValue(depth int) (any, error) {
	if depth > maxPDFValueDepth {
		return nil, errPDFInvalid
	}
	if err := p.doc.tick(); err != nil {
		return nil, err
	}
	if err := p.skipWS(); err != nil {
		return nil, err
	}
	if p.pos >= p.limit {
		return nil, errPDFInvalid
	}
	c := p.data[p.pos]
	switch {
	case c == '<' && p.pos+1 < p.limit && p.data[p.pos+1] == '<':
		return p.parseDict(depth + 1)
	case c == '[':
		return p.parseArray(depth + 1)
	case c == '/':
		return p.parseName()
	case c == '(':
		return p.parseLiteralString()
	case c == '<':
		return p.parseHexString()
	case c == '+' || c == '-' || c == '.' || (c >= '0' && c <= '9'):
		return p.parseNumberOrRef()
	default:
		return p.parseKeyword()
	}
}

func (p *pdfParser) parseName() (pdfName, error) {
	// p.data[p.pos] == '/'
	p.pos++
	var b strings.Builder
	iter := 0
	for p.pos < p.limit {
		c := p.data[p.pos]
		if isPDFDelimiter(c) || isPDFWhitespace(c) {
			break
		}
		iter++
		if iter&0x7f == 0 {
			if err := p.doc.tick(); err != nil {
				return "", err
			}
		}
		if c == '#' && p.pos+2 < p.limit {
			hi, ok1 := hexNibble(p.data[p.pos+1])
			lo, ok2 := hexNibble(p.data[p.pos+2])
			if ok1 && ok2 {
				if b.Len() < 256 {
					b.WriteByte(hi<<4 | lo)
				}
				p.pos += 3
				continue
			}
		}
		if b.Len() < 256 {
			b.WriteByte(c)
		}
		p.pos++
	}
	return pdfName(b.String()), nil
}

func (p *pdfParser) parseLiteralString() ([]byte, error) {
	// p.data[p.pos] == '('
	p.pos++
	out := make([]byte, 0, 32)
	depth := 1
	iter := 0
	for p.pos < p.limit {
		iter++
		if iter&0x7f == 0 {
			if err := p.doc.tick(); err != nil {
				return nil, err
			}
		}
		c := p.data[p.pos]
		if c == '\\' {
			p.pos++
			if p.pos >= p.limit {
				break
			}
			esc := p.data[p.pos]
			switch esc {
			case 'n':
				appendPDFLiteralByte(&out, '\n')
				p.pos++
			case 'r':
				appendPDFLiteralByte(&out, '\r')
				p.pos++
			case 't':
				appendPDFLiteralByte(&out, '\t')
				p.pos++
			case 'b':
				appendPDFLiteralByte(&out, '\b')
				p.pos++
			case 'f':
				appendPDFLiteralByte(&out, '\f')
				p.pos++
			case '(', ')', '\\':
				appendPDFLiteralByte(&out, esc)
				p.pos++
			case '\r':
				p.pos++
				if p.pos < p.limit && p.data[p.pos] == '\n' {
					p.pos++
				}
			case '\n':
				p.pos++
			default:
				if esc >= '0' && esc <= '7' {
					val := 0
					count := 0
					for p.pos < p.limit && count < 3 && p.data[p.pos] >= '0' && p.data[p.pos] <= '7' {
						val = val*8 + int(p.data[p.pos]-'0')
						p.pos++
						count++
					}
					appendPDFLiteralByte(&out, byte(val))
				} else {
					appendPDFLiteralByte(&out, esc)
					p.pos++
				}
			}
			continue
		}
		if c == '(' {
			depth++
			appendPDFLiteralByte(&out, c)
			p.pos++
			continue
		}
		if c == ')' {
			depth--
			p.pos++
			if depth == 0 {
				return out, nil
			}
			appendPDFLiteralByte(&out, c)
			continue
		}
		appendPDFLiteralByte(&out, c)
		p.pos++
	}
	return out, nil
}

func appendPDFLiteralByte(out *[]byte, c byte) {
	if len(*out) < maxPDFLiteralBytes {
		*out = append(*out, c)
	}
}

func (p *pdfParser) parseHexString() ([]byte, error) {
	// p.data[p.pos] == '<'
	p.pos++
	out := make([]byte, 0, 32)
	var hi byte
	haveHi := false
	iter := 0
	for p.pos < p.limit {
		iter++
		if iter&0x7f == 0 {
			if err := p.doc.tick(); err != nil {
				return nil, err
			}
		}
		c := p.data[p.pos]
		p.pos++
		if c == '>' {
			break
		}
		if isPDFWhitespace(c) {
			continue
		}
		n, ok := hexNibble(c)
		if !ok {
			continue
		}
		if !haveHi {
			hi = n
			haveHi = true
			continue
		}
		if len(out) < maxPDFLiteralBytes {
			out = append(out, hi<<4|n)
		}
		haveHi = false
	}
	if haveHi && len(out) < maxPDFLiteralBytes {
		out = append(out, hi<<4)
	}
	return out, nil
}

func (p *pdfParser) parseNumberOrRef() (any, error) {
	data := p.data
	start := p.pos
	p.pos++
	for p.pos < p.limit && isPDFNumberChar(data[p.pos]) {
		p.pos++
		if p.pos-start > 32 {
			return nil, errPDFInvalid
		}
	}
	tok := string(data[start:p.pos])
	if isIntToken(tok) {
		n, err := strconv.Atoi(tok)
		if err == nil {
			save := p.pos
			if err := p.skipWS(); err != nil {
				return nil, err
			}
			if p.pos < p.limit && (data[p.pos] == '+' || data[p.pos] == '-' || (data[p.pos] >= '0' && data[p.pos] <= '9')) {
				gstart := p.pos
				if data[p.pos] == '+' || data[p.pos] == '-' {
					p.pos++
				}
				for p.pos < p.limit && data[p.pos] >= '0' && data[p.pos] <= '9' {
					p.pos++
					if p.pos-gstart > 12 {
						break
					}
				}
				gtok := string(data[gstart:p.pos])
				if isIntToken(gtok) {
					if gen, gerr := strconv.Atoi(gtok); gerr == nil {
						if err := p.skipWS(); err != nil {
							return nil, err
						}
						if p.pos < p.limit && data[p.pos] == 'R' {
							after := p.pos + 1
							if after >= p.limit || isPDFDelimiter(data[after]) || isPDFWhitespace(data[after]) {
								p.pos = after
								return pdfRef{num: n, gen: gen}, nil
							}
						}
					}
				}
			}
			p.pos = save
			return n, nil
		}
	}
	f, err := strconv.ParseFloat(tok, 64)
	if err != nil {
		return nil, errPDFInvalid
	}
	return f, nil
}

func (p *pdfParser) parseKeyword() (any, error) {
	start := p.pos
	for p.pos < p.limit && !isPDFDelimiter(p.data[p.pos]) && !isPDFWhitespace(p.data[p.pos]) {
		p.pos++
		if p.pos-start > 32 {
			return nil, errPDFInvalid
		}
	}
	if p.pos == start {
		return nil, errPDFInvalid
	}
	switch string(p.data[start:p.pos]) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	default:
		return nil, errPDFInvalid
	}
}

func (p *pdfParser) parseArray(depth int) (pdfArray, error) {
	p.pos++ // '['
	arr := make(pdfArray, 0, 8)
	for {
		if err := p.doc.tick(); err != nil {
			return nil, err
		}
		if err := p.skipWS(); err != nil {
			return nil, err
		}
		if p.pos >= p.limit {
			return arr, nil
		}
		if p.data[p.pos] == ']' {
			p.pos++
			return arr, nil
		}
		val, err := p.parseValue(depth)
		if err != nil {
			return nil, err
		}
		if len(arr) >= maxPDFArrayEntries {
			return nil, errPDFInvalid
		}
		arr = append(arr, val)
	}
}

func (p *pdfParser) parseDict(depth int) (pdfDict, error) {
	p.pos += 2 // '<<'
	dict := make(pdfDict, 8)
	for {
		if err := p.doc.tick(); err != nil {
			return nil, err
		}
		if err := p.skipWS(); err != nil {
			return nil, err
		}
		if p.pos >= p.limit {
			return dict, nil
		}
		if p.pos+1 < p.limit && p.data[p.pos] == '>' && p.data[p.pos+1] == '>' {
			p.pos += 2
			return dict, nil
		}
		if p.data[p.pos] != '/' {
			return nil, errPDFInvalid
		}
		key, err := p.parseName()
		if err != nil {
			return nil, err
		}
		if err := p.skipWS(); err != nil {
			return nil, err
		}
		val, err := p.parseValue(depth)
		if err != nil {
			return nil, err
		}
		if len(dict) >= maxPDFDictEntries {
			return nil, errPDFInvalid
		}
		dict[string(key)] = val
	}
}

// ---- object table ----

func parsePDFIndirectHeader(data []byte, objPos int) (num, gen, headerPos, bodyPos int, ok bool) {
	after := objPos + 3
	if after < len(data) && !isPDFWhitespace(data[after]) && !isPDFDelimiter(data[after]) {
		return 0, 0, 0, 0, false
	}
	i := objPos - 1
	if i < 0 || !isPDFWhitespace(data[i]) {
		return 0, 0, 0, 0, false
	}
	for ws := 0; i >= 0 && isPDFWhitespace(data[i]); ws++ {
		if ws > 256 {
			return 0, 0, 0, 0, false
		}
		i--
	}
	genEnd := i + 1
	for digits := 0; i >= 0 && data[i] >= '0' && data[i] <= '9'; digits++ {
		if digits >= 6 {
			return 0, 0, 0, 0, false
		}
		i--
	}
	genStart := i + 1
	if genStart == genEnd {
		return 0, 0, 0, 0, false
	}
	if i < 0 || !isPDFWhitespace(data[i]) {
		return 0, 0, 0, 0, false
	}
	for ws := 0; i >= 0 && isPDFWhitespace(data[i]); ws++ {
		if ws > 256 {
			return 0, 0, 0, 0, false
		}
		i--
	}
	numEnd := i + 1
	for digits := 0; i >= 0 && data[i] >= '0' && data[i] <= '9'; digits++ {
		if digits >= 10 {
			return 0, 0, 0, 0, false
		}
		i--
	}
	numStart := i + 1
	if numStart == numEnd {
		return 0, 0, 0, 0, false
	}
	if i >= 0 && !isPDFWhitespace(data[i]) && !isPDFDelimiter(data[i]) {
		return 0, 0, 0, 0, false
	}
	n, err1 := strconv.Atoi(string(data[numStart:numEnd]))
	g, err2 := strconv.Atoi(string(data[genStart:genEnd]))
	if err1 != nil || err2 != nil || n <= 0 || g < 0 {
		return 0, 0, 0, 0, false
	}
	return n, g, numStart, after, true
}

func directPDFInt(v any) (int, bool) {
	if n, ok := v.(int); ok {
		return n, true
	}
	return 0, false
}

func pdfEndstreamFollows(data []byte, pos int) bool {
	if pos < 0 || pos > len(data) {
		return false
	}
	i := pos
	for steps := 0; i < len(data) && steps < 8; steps++ {
		c := data[i]
		if c == '\r' || c == '\n' || c == ' ' || c == '\t' {
			i++
			continue
		}
		break
	}
	return bytes.HasPrefix(data[i:], []byte("endstream"))
}

func (d *pdfDoc) storeObject(num, pos int, val any) {
	if num <= 0 {
		return
	}
	if e, ok := d.objects[num]; ok {
		if pos >= e.pos {
			e.value = val
			e.pos = pos
			d.objects[num] = e
		}
		return
	}
	if len(d.objects) >= maxPDFObjects {
		return
	}
	d.objects[num] = pdfObjEntry{value: val, pos: pos}
}

func (d *pdfDoc) scanObjects() error {
	pos := 0
	search := []byte("obj")
	for pos < len(d.data) {
		if err := d.tick(); err != nil {
			return err
		}
		idx := bytes.Index(d.data[pos:], search)
		if idx < 0 {
			break
		}
		kpos := pos + idx
		after := kpos + 3
		if after < len(d.data) && !isPDFWhitespace(d.data[after]) && !isPDFDelimiter(d.data[after]) {
			pos = after
			continue
		}
		num, _, headerPos, bodyPos, ok := parsePDFIndirectHeader(d.data, kpos)
		if !ok || headerPos < pos || bodyPos > len(d.data) {
			pos = after
			continue
		}
		p := &pdfParser{doc: d, data: d.data, pos: bodyPos, limit: len(d.data)}
		val, perr := p.parseValue(0)
		if perr != nil {
			if pdfIsAbort(perr) {
				return perr
			}
			pos = after
			continue
		}
		if err := p.skipWS(); err != nil {
			return err
		}
		if dict, isDict := val.(pdfDict); isDict && p.pos+6 <= p.limit &&
			string(p.data[p.pos:p.pos+6]) == "stream" {
			afterKw := p.pos + len("stream")
			if afterKw < p.limit && (p.data[afterKw] == '\r' || p.data[afterKw] == '\n') {
				streamStart := afterKw
				if p.data[streamStart] == '\r' && streamStart+1 < p.limit && p.data[streamStart+1] == '\n' {
					streamStart += 2
				} else {
					streamStart++
				}
				advance := -1
				if lv, lok := directPDFInt(dict["Length"]); lok && lv >= 0 && streamStart+lv <= len(d.data) {
					end := streamStart + lv
					if pdfEndstreamFollows(d.data, end) {
						advance = end + len("endstream")
					}
				}
				if advance < 0 {
					if eidx := bytes.Index(d.data[streamStart:], []byte("endstream")); eidx >= 0 {
						advance = streamStart + eidx + len("endstream")
					} else {
						advance = len(d.data)
					}
				}
				d.storeObject(num, headerPos, &pdfStreamObj{dict: dict, start: streamStart, pos: headerPos})
				if advance <= kpos {
					advance = after
				}
				pos = advance
				continue
			}
		}
		d.storeObject(num, headerPos, val)
		next := p.pos
		if next <= kpos {
			next = after
		}
		pos = next
	}
	return nil
}

func parsePDFIntAt(s []byte, pos int) (val, next int, ok bool) {
	i := pos
	for i < len(s) && isPDFWhitespace(s[i]) {
		i++
	}
	start := i
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start || i-start > 12 {
		return 0, pos, false
	}
	v, err := strconv.Atoi(string(s[start:i]))
	if err != nil {
		return 0, pos, false
	}
	return v, i, true
}

func (d *pdfDoc) unpackObjectStreams() error {
	type stmEnt struct {
		pos int
		st  *pdfStreamObj
	}
	var streams []stmEnt
	for _, e := range d.objects {
		st, ok := e.value.(*pdfStreamObj)
		if !ok || st == nil {
			continue
		}
		typ, _ := st.dict["Type"].(pdfName)
		_, hasN := st.dict["N"]
		_, hasFirst := st.dict["First"]
		if typ == "ObjStm" || (typ == "" && hasN && hasFirst) {
			streams = append(streams, stmEnt{pos: e.pos, st: st})
		}
	}
	if len(streams) == 0 {
		return nil
	}
	sort.Slice(streams, func(i, j int) bool { return streams[i].pos < streams[j].pos })
	if len(streams) > maxPDFObjStm {
		streams = streams[:maxPDFObjStm]
	}
	for _, ent := range streams {
		if err := d.tick(); err != nil {
			return err
		}
		st := ent.st
		nVal, okN := d.resolveInt(st.dict["N"])
		firstVal, okF := d.resolveInt(st.dict["First"])
		if !okN || !okF || nVal <= 0 || nVal > maxPDFObjects || firstVal <= 0 {
			continue
		}
		payload, derr := d.decodeStream(st)
		if derr != nil {
			if pdfIsAbort(derr) {
				return derr
			}
			continue
		}
		if payload == nil || firstVal > len(payload) {
			continue
		}
		header := payload[:firstVal]
		nums := make([]int, nVal)
		offs := make([]int, nVal)
		pos := 0
		valid := true
		for i := 0; i < nVal; i++ {
			if err := d.tick(); err != nil {
				return err
			}
			num, next, ok := parsePDFIntAt(header, pos)
			if !ok {
				valid = false
				break
			}
			off, next2, ok := parsePDFIntAt(header, next)
			if !ok || num <= 0 || off < 0 {
				valid = false
				break
			}
			nums[i] = num
			offs[i] = off
			pos = next2
		}
		if !valid {
			continue
		}
		prev := -1
		for i := 0; i < nVal; i++ {
			if offs[i] <= prev || firstVal+offs[i] >= len(payload) {
				valid = false
				break
			}
			prev = offs[i]
		}
		if !valid {
			continue
		}
		for i := 0; i < nVal; i++ {
			if err := d.tick(); err != nil {
				return err
			}
			start := firstVal + offs[i]
			end := len(payload)
			if i+1 < nVal {
				end = firstVal + offs[i+1]
			}
			if start >= end || end > len(payload) {
				continue
			}
			p := &pdfParser{doc: d, data: payload, pos: start, limit: end}
			val, perr := p.parseValue(0)
			if perr != nil {
				if pdfIsAbort(perr) {
					return perr
				}
				continue
			}
			d.storeObject(nums[i], ent.pos, val)
		}
	}
	return nil
}

// ---- graph resolution ----

func (d *pdfDoc) resolve(v any) any {
	for i := 0; i < 8; i++ {
		ref, ok := v.(pdfRef)
		if !ok {
			return v
		}
		e, exists := d.objects[ref.num]
		if !exists {
			return nil
		}
		v = e.value
	}
	return nil
}

func (d *pdfDoc) resolveDict(v any) pdfDict {
	if v == nil {
		return nil
	}
	if dd, ok := d.resolve(v).(pdfDict); ok {
		return dd
	}
	return nil
}

func (d *pdfDoc) resolveInt(v any) (int, bool) {
	if n, ok := d.resolve(v).(int); ok {
		return n, true
	}
	return 0, false
}

func (d *pdfDoc) findRootRef() (pdfRef, bool, error) {
	var best pdfRef
	bestPos := -1
	consider := func(v any, pos int) {
		ref, ok := v.(pdfRef)
		if !ok || ref.num <= 0 {
			return
		}
		if _, exists := d.objects[ref.num]; !exists {
			return
		}
		catalog := d.resolveDict(ref)
		if catalog == nil {
			return
		}
		if _, hasPages := catalog["Pages"]; !hasPages {
			return
		}
		if pos > bestPos {
			best = ref
			bestPos = pos
		}
	}
	// 1. Trailer dictionaries.
	searchPos := 0
	for searchPos < len(d.data) {
		if err := d.tick(); err != nil {
			if pdfIsCtxErr(err) {
				return pdfRef{}, false, err
			}
			break
		}
		idx := bytes.Index(d.data[searchPos:], []byte("trailer"))
		if idx < 0 {
			break
		}
		tpos := searchPos + idx
		searchPos = tpos + len("trailer")
		if tpos > 0 && isPDFLetter(d.data[tpos-1]) {
			continue
		}
		if searchPos < len(d.data) && isPDFLetter(d.data[searchPos]) {
			continue
		}
		p := &pdfParser{doc: d, data: d.data, pos: searchPos, limit: len(d.data)}
		if err := p.skipWS(); err != nil {
			if pdfIsCtxErr(err) {
				return pdfRef{}, false, err
			}
			continue
		}
		if p.pos+1 >= p.limit || p.data[p.pos] != '<' || p.data[p.pos+1] != '<' {
			continue
		}
		val, err := p.parseDict(1)
		if err != nil {
			if pdfIsAbort(err) {
				if pdfIsCtxErr(err) {
					return pdfRef{}, false, err
				}
				break
			}
			continue
		}
		if rv, ok := val["Root"]; ok {
			consider(rv, tpos)
		}
	}
	// 2. XRef streams / any parsed dictionary carrying /Root.
	for _, e := range d.objects {
		switch v := e.value.(type) {
		case pdfDict:
			if rv, ok := v["Root"]; ok {
				consider(rv, e.pos)
			}
		case *pdfStreamObj:
			if v != nil {
				if rv, ok := v.dict["Root"]; ok {
					consider(rv, e.pos)
				}
			}
		}
	}
	// 3. Raw last /Root N G R fallback only when Steps 1-2 found no valid root.
	if bestPos < 0 {
		pos := 0
		for pos < len(d.data) {
			if err := d.tick(); err != nil {
				if pdfIsCtxErr(err) {
					return pdfRef{}, false, err
				}
				break
			}
			idx := bytes.Index(d.data[pos:], []byte("/Root"))
			if idx < 0 {
				break
			}
			rpos := pos + idx
			pos = rpos + len("/Root")
			if pos < len(d.data) && !isPDFWhitespace(d.data[pos]) && !isPDFDelimiter(d.data[pos]) {
				continue
			}
			p := &pdfParser{doc: d, data: d.data, pos: pos, limit: len(d.data)}
			if err := p.skipWS(); err != nil {
				if pdfIsCtxErr(err) {
					return pdfRef{}, false, err
				}
				continue
			}
			if p.pos >= p.limit || !(d.data[p.pos] == '+' || d.data[p.pos] == '-' || (d.data[p.pos] >= '0' && d.data[p.pos] <= '9')) {
				continue
			}
			val, err := p.parseNumberOrRef()
			if err != nil {
				if pdfIsCtxErr(err) {
					return pdfRef{}, false, err
				}
				continue
			}
			if ref, ok := val.(pdfRef); ok {
				consider(ref, rpos)
			}
		}
	}
	if bestPos < 0 {
		return pdfRef{}, false, nil
	}
	return best, true, nil
}

type pdfPage struct {
	dict      pdfDict
	resources pdfDict
}

type pdfPageWalk struct {
	visited map[int]struct{}
	nodes   int
	pages   []pdfPage
}

func (d *pdfDoc) collectPages() ([]pdfPage, error) {
	ref, ok, err := d.findRootRef()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	catalog := d.resolveDict(ref)
	if catalog == nil {
		return nil, nil
	}
	pagesVal, ok := catalog["Pages"]
	if !ok || pagesVal == nil {
		return nil, nil
	}
	w := &pdfPageWalk{visited: make(map[int]struct{})}
	if err := d.walkPagesNode(pagesVal, nil, 0, w); err != nil {
		if pdfIsCtxErr(err) {
			return w.pages, err
		}
		if errors.Is(err, errPDFStopped) {
			return w.pages, nil
		}
		return w.pages, err
	}
	return w.pages, nil
}

func (d *pdfDoc) walkPagesNode(node any, inherited pdfDict, depth int, w *pdfPageWalk) error {
	if len(w.pages) >= maxPDFPages || depth > maxPDFDepth {
		return nil
	}
	if err := d.tick(); err != nil {
		return err
	}
	w.nodes++
	if w.nodes > maxPDFNodes {
		return nil
	}
	var nd pdfDict
	switch v := node.(type) {
	case pdfRef:
		if _, seen := w.visited[v.num]; seen {
			return nil
		}
		w.visited[v.num] = struct{}{}
		nd = d.resolveDict(v)
	case pdfDict:
		nd = v
	default:
		return nil
	}
	if nd == nil {
		return nil
	}
	res := inherited
	if rv, ok := nd["Resources"]; ok {
		if rd := d.resolveDict(rv); rd != nil {
			res = rd
		}
	}
	typ, _ := nd["Type"].(pdfName)
	if kidsVal, hasKids := nd["Kids"]; hasKids {
		kids, ok := d.resolve(kidsVal).(pdfArray)
		if !ok {
			return nil
		}
		for _, kid := range kids {
			if len(w.pages) >= maxPDFPages {
				return nil
			}
			if err := d.walkPagesNode(kid, res, depth+1, w); err != nil {
				return err
			}
		}
		return nil
	}
	if typ == "Page" || (typ == "" && (nd["Contents"] != nil || nd["MediaBox"] != nil)) {
		w.pages = append(w.pages, pdfPage{dict: nd, resources: res})
	}
	return nil
}

// ---- stream decoding ----

func (d *pdfDoc) streamPayload(s *pdfStreamObj) ([]byte, bool) {
	if s == nil || s.start < 0 || s.start > len(d.data) {
		return nil, false
	}
	length, ok := d.resolveInt(s.dict["Length"])
	if !ok || length < 0 {
		return nil, false
	}
	end := s.start + length
	if end < s.start || end > len(d.data) {
		return nil, false
	}
	if !pdfEndstreamFollows(d.data, end) {
		return nil, false
	}
	return d.data[s.start:end], true
}

func checkPDFFilterName(name string) (flate bool, ok bool) {
	switch name {
	case "FlateDecode", "Fl":
		return true, true
	default:
		return false, false
	}
}

func (d *pdfDoc) streamFilterOK(dict pdfDict) (flate bool, ok bool) {
	fv, has := dict["Filter"]
	if !has || fv == nil {
		return false, true
	}
	resolved := d.resolve(fv)
	switch f := resolved.(type) {
	case nil:
		return false, true
	case pdfName:
		return checkPDFFilterName(string(f))
	case pdfArray:
		if len(f) == 0 {
			return false, true
		}
		if len(f) != 1 {
			return false, false
		}
		el := d.resolve(f[0])
		if el == nil {
			return false, false
		}
		name, ok := el.(pdfName)
		if !ok {
			return false, false
		}
		return checkPDFFilterName(string(name))
	default:
		return false, false
	}
}

func (d *pdfDoc) checkPredictor(dd pdfDict) bool {
	pv, has := dd["Predictor"]
	if !has {
		return true
	}
	n, ok := d.resolveInt(pv)
	if !ok {
		return false
	}
	return n <= 1
}

func (d *pdfDoc) streamPredictorOK(dict pdfDict) bool {
	dp, has := dict["DecodeParms"]
	if !has || dp == nil {
		return true
	}
	resolved := d.resolve(dp)
	switch v := resolved.(type) {
	case nil:
		return true
	case pdfDict:
		return d.checkPredictor(v)
	case pdfArray:
		for _, el := range v {
			rv := d.resolve(el)
			if rv == nil {
				continue
			}
			dd, ok := rv.(pdfDict)
			if !ok {
				return false
			}
			if !d.checkPredictor(dd) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (d *pdfDoc) inflateBounded(payload []byte) ([]byte, bool, error) {
	zr, err := zlib.NewReader(bytes.NewReader(payload))
	if err != nil {
		return nil, false, nil
	}
	defer zr.Close()
	var out bytes.Buffer
	buf := make([]byte, 16*1024)
	stalls := 0
	for {
		if err := d.tick(); err != nil {
			if pdfIsCtxErr(err) || errors.Is(err, errPDFStopped) {
				return nil, false, err
			}
			return nil, false, nil
		}
		n, rerr := zr.Read(buf)
		if n > 0 {
			stalls = 0
			if n > d.budgetBytes {
				return nil, false, nil
			}
			d.budgetBytes -= n
			out.Write(buf[:n])
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return out.Bytes(), true, nil
			}
			// Corrupt/truncated Flate stream: skip, never feed raw bytes.
			return nil, false, nil
		}
		if n == 0 {
			stalls++
			if stalls > 4 {
				return nil, false, nil
			}
		}
	}
}

func (d *pdfDoc) decodeStream(s *pdfStreamObj) ([]byte, error) {
	if s == nil {
		return nil, nil
	}
	if typ, _ := s.dict["Type"].(pdfName); typ == "XRef" {
		return nil, nil
	}
	if sub, _ := s.dict["Subtype"].(pdfName); sub == "Image" {
		return nil, nil
	}
	if d.streams >= maxPDFStreams {
		return nil, nil
	}
	d.streams++
	payload, ok := d.streamPayload(s)
	if !ok {
		return nil, nil
	}
	flate, ok := d.streamFilterOK(s.dict)
	if !ok {
		return nil, nil
	}
	if !d.streamPredictorOK(s.dict) {
		return nil, nil
	}
	if d.budgetBytes <= 0 {
		return nil, nil
	}
	if flate {
		out, ok, err := d.inflateBounded(payload)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		return out, nil
	}
	if len(payload) > d.budgetBytes {
		payload = payload[:d.budgetBytes]
	}
	if len(payload) == 0 {
		return nil, nil
	}
	d.budgetBytes -= len(payload)
	return payload, nil
}

// ---- fonts and ToUnicode CMaps ----

type pdfCodeRange struct {
	lo []byte
	hi []byte
}

type pdfCMap struct {
	ranges []pdfCodeRange
	m      map[string]string
	widths map[int]struct{}
}

type pdfFontInfo struct {
	cmap *pdfCMap
}

func decodeCMapUTF16(raw []byte) (string, bool) {
	if len(raw) == 0 || len(raw)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = uint16(raw[2*i])<<8 | uint16(raw[2*i+1])
	}
	decoded := utf16.Decode(units)
	var b strings.Builder
	for _, r := range decoded {
		if r == utf8.RuneError {
			return "", false
		}
		b.WriteRune(r)
	}
	return b.String(), true
}

func decodeCMapIncrement(dst []byte, step uint64) (string, bool) {
	if len(dst) == 0 || len(dst)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(dst)/2)
	for i := range units {
		units[i] = uint16(dst[2*i])<<8 | uint16(dst[2*i+1])
	}
	last := len(units) - 1
	sum := uint64(units[last]) + step
	if sum > 0xFFFF {
		return "", false
	}
	units[last] = uint16(sum)
	decoded := utf16.Decode(units)
	var b strings.Builder
	for _, r := range decoded {
		if r == utf8.RuneError {
			return "", false
		}
		b.WriteRune(r)
	}
	return b.String(), true
}

func encodeCMapCode(v uint32, width int) []byte {
	out := make([]byte, width)
	for i := width - 1; i >= 0; i-- {
		out[i] = byte(v)
		v >>= 8
	}
	return out
}

func decodeCMapCode(b []byte) uint32 {
	var v uint32
	for _, c := range b {
		v = v<<8 | uint32(c)
	}
	return v
}

func (c *pdfCMap) inCodespace(code []byte) bool {
	if len(c.ranges) == 0 {
		return true
	}
	for _, r := range c.ranges {
		if len(r.lo) != len(code) {
			continue
		}
		if bytes.Compare(code, r.lo) >= 0 && bytes.Compare(code, r.hi) <= 0 {
			return true
		}
	}
	return false
}

func (c *pdfCMap) writeCode(b *strings.Builder, code []byte) {
	if s, ok := c.m[string(code)]; ok {
		b.WriteString(s)
		return
	}
	switch len(code) {
	case 1:
		cu := code[0]
		if cu == 0 || cu == 0x9f || cu == 0xad {
			return
		}
		r := rune(cu)
		if cu >= 0x80 {
			if rr, ok := pdfDocDifferences[cu]; ok {
				r = rr
			}
		}
		if r == 0 || unicode.IsControl(r) {
			return
		}
		b.WriteRune(r)
	case 2:
		u := uint16(code[0])<<8 | uint16(code[1])
		if u == 0 || (u >= 0xD800 && u <= 0xDFFF) {
			return
		}
		r := rune(u)
		if !unicode.IsPrint(r) && !unicode.IsSpace(r) {
			return
		}
		b.WriteRune(r)
	}
}

func (c *pdfCMap) decodeText(raw []byte) string {
	if c == nil || len(c.m) == 0 || len(raw) == 0 {
		return ""
	}
	widths := make([]int, 0, len(c.widths))
	for w := range c.widths {
		if w >= 1 && w <= 4 {
			widths = append(widths, w)
		}
	}
	if len(widths) == 0 {
		widths = append(widths, 1)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(widths)))
	var b strings.Builder
	i := 0
	for i < len(raw) {
		matchedSpace := -1
		picked := -1
		for wi, w := range widths {
			if i+w > len(raw) {
				continue
			}
			code := raw[i : i+w]
			if !c.inCodespace(code) {
				continue
			}
			if matchedSpace < 0 {
				matchedSpace = wi
			}
			if _, ok := c.m[string(code)]; ok {
				picked = wi
				break
			}
		}
		if picked >= 0 || matchedSpace >= 0 {
			wi := matchedSpace
			if picked >= 0 {
				wi = picked
			}
			w := widths[wi]
			code := raw[i : i+w]
			c.writeCode(&b, code)
			i += w
			continue
		}
		w := widths[len(widths)-1]
		if w < 1 {
			w = 1
		}
		if i+w > len(raw) {
			w = len(raw) - i
		}
		code := raw[i : i+w]
		i += w
		c.writeCode(&b, code)
	}
	return b.String()
}

type cmapTokKind int

const (
	cmapEOF cmapTokKind = iota
	cmapWord
	cmapHex
	cmapLBracket
	cmapRBracket
)

type cmapToken struct {
	kind cmapTokKind
	word string
	hex  []byte
}

type pdfCMapParser struct {
	doc  *pdfDoc
	data []byte
	pos  int
}

func (p *pdfCMapParser) next() (cmapToken, error) {
	iter := 0
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		if isPDFWhitespace(c) {
			p.pos++
			iter++
			if iter&0x7f == 0 {
				if err := p.doc.tick(); err != nil {
					return cmapToken{}, err
				}
			}
			continue
		}
		if c == '%' {
			for p.pos < len(p.data) && p.data[p.pos] != '\n' && p.data[p.pos] != '\r' {
				p.pos++
				iter++
				if iter&0x7f == 0 {
					if err := p.doc.tick(); err != nil {
						return cmapToken{}, err
					}
				}
			}
			continue
		}
		if err := p.doc.tick(); err != nil {
			return cmapToken{}, err
		}
		if c == '(' {
			p.pos++
			depth := 1
			for p.pos < len(p.data) && depth > 0 {
				ch := p.data[p.pos]
				p.pos++
				if ch == '\\' {
					if p.pos < len(p.data) {
						p.pos++
					}
				} else if ch == '(' {
					depth++
				} else if ch == ')' {
					depth--
				}
				iter++
				if iter&0x7f == 0 {
					if err := p.doc.tick(); err != nil {
						return cmapToken{}, err
					}
				}
			}
			continue
		}
		switch c {
		case '[':
			p.pos++
			return cmapToken{kind: cmapLBracket}, nil
		case ']':
			p.pos++
			return cmapToken{kind: cmapRBracket}, nil
		case '<':
			if p.pos+1 < len(p.data) && p.data[p.pos+1] == '<' {
				p.pos += 2
				return cmapToken{kind: cmapWord, word: "<<"}, nil
			}
			raw, next, err := p.doc.parsePDFHexStringCtx(p.data, p.pos+1)
			if err != nil {
				return cmapToken{}, err
			}
			p.pos = next
			return cmapToken{kind: cmapHex, hex: raw}, nil
		case '>':
			p.pos++
			if p.pos < len(p.data) && p.data[p.pos] == '>' {
				p.pos++
				return cmapToken{kind: cmapWord, word: ">>"}, nil
			}
			return cmapToken{kind: cmapWord, word: ">"}, nil
		default:
			start := p.pos
			p.pos++
			for p.pos < len(p.data) && !isPDFDelimiter(p.data[p.pos]) && !isPDFWhitespace(p.data[p.pos]) {
				p.pos++
				iter++
				if iter&0x7f == 0 {
					if err := p.doc.tick(); err != nil {
						return cmapToken{}, err
					}
				}
			}
			return cmapToken{kind: cmapWord, word: string(p.data[start:p.pos])}, nil
		}
	}
	return cmapToken{kind: cmapEOF}, nil
}

func (p *pdfCMapParser) drainArray() error {
	for {
		t, err := p.next()
		if err != nil {
			return err
		}
		if t.kind == cmapEOF || t.kind == cmapRBracket {
			return nil
		}
	}
}

func (p *pdfCMapParser) parseCodeSpaceRanges(cm *pdfCMap) error {
	for {
		tok, err := p.next()
		if err != nil {
			return err
		}
		if tok.kind == cmapEOF {
			return nil
		}
		if tok.kind == cmapWord && tok.word == "endcodespacerange" {
			return nil
		}
		if tok.kind != cmapHex {
			continue
		}
		hiTok, err := p.next()
		if err != nil {
			return err
		}
		if hiTok.kind == cmapEOF {
			return nil
		}
		if hiTok.kind != cmapHex {
			continue
		}
		if len(tok.hex) == 0 || len(tok.hex) > 4 || len(tok.hex) != len(hiTok.hex) {
			continue
		}
		if bytes.Compare(tok.hex, hiTok.hex) > 0 {
			continue
		}
		if len(cm.ranges) >= maxPDFRanges {
			continue
		}
		cm.ranges = append(cm.ranges, pdfCodeRange{
			lo: append([]byte(nil), tok.hex...),
			hi: append([]byte(nil), hiTok.hex...),
		})
		cm.widths[len(tok.hex)] = struct{}{}
	}
}

func (p *pdfCMapParser) parseBFChars(cm *pdfCMap) error {
	for {
		tok, err := p.next()
		if err != nil {
			return err
		}
		if tok.kind == cmapEOF {
			return nil
		}
		if tok.kind == cmapWord && tok.word == "endbfchar" {
			return nil
		}
		if tok.kind != cmapHex {
			continue
		}
		dst, err := p.next()
		if err != nil {
			return err
		}
		if dst.kind == cmapEOF {
			return nil
		}
		if dst.kind != cmapHex {
			continue
		}
		if len(tok.hex) == 0 || len(tok.hex) > 4 || len(cm.m) >= maxCMapTotalEntries {
			continue
		}
		s, ok := decodeCMapUTF16(dst.hex)
		if !ok {
			continue
		}
		cm.m[string(tok.hex)] = s
		cm.widths[len(tok.hex)] = struct{}{}
	}
}

func (p *pdfCMapParser) parseBFRanges(cm *pdfCMap) error {
	for {
		tok, err := p.next()
		if err != nil {
			return err
		}
		if tok.kind == cmapEOF {
			return nil
		}
		if tok.kind == cmapWord && tok.word == "endbfrange" {
			return nil
		}
		if tok.kind != cmapHex {
			continue
		}
		hiTok, err := p.next()
		if err != nil {
			return err
		}
		if hiTok.kind == cmapEOF {
			return nil
		}
		if hiTok.kind == cmapWord && hiTok.word == "endbfrange" {
			return nil
		}
		if hiTok.kind != cmapHex {
			continue
		}
		dst, err := p.next()
		if err != nil {
			return err
		}
		if dst.kind == cmapEOF {
			return nil
		}
		if dst.kind == cmapWord && dst.word == "endbfrange" {
			return nil
		}
		bad := len(tok.hex) == 0 || len(tok.hex) > 4 || len(tok.hex) != len(hiTok.hex)
		var count uint64
		var lo uint32
		if !bad {
			lo = decodeCMapCode(tok.hex)
			hi := decodeCMapCode(hiTok.hex)
			if hi < lo {
				bad = true
			} else {
				count = uint64(hi) - uint64(lo) + 1
				if count > maxCMapRangeEntries {
					bad = true
				}
			}
		}
		if bad {
			if dst.kind == cmapLBracket {
				if err := p.drainArray(); err != nil {
					return err
				}
			}
			continue
		}
		if uint64(len(cm.m))+count > maxCMapTotalEntries {
			if dst.kind == cmapLBracket {
				if err := p.drainArray(); err != nil {
					return err
				}
			}
			continue
		}
		width := len(tok.hex)
		switch dst.kind {
		case cmapHex:
			if len(dst.hex) == 0 || len(dst.hex)%2 != 0 {
				continue
			}
			for k := uint64(0); k < count; k++ {
				s, ok := decodeCMapIncrement(dst.hex, k)
				if !ok {
					continue
				}
				code := encodeCMapCode(lo+uint32(k), width)
				cm.m[string(code)] = s
				cm.widths[width] = struct{}{}
			}
		case cmapLBracket:
			vals := make([][]byte, 0, count)
			badArr := false
			seenTokens := 0
			for {
				t, err := p.next()
				if err != nil {
					return err
				}
				if t.kind == cmapEOF {
					return nil
				}
				if t.kind == cmapRBracket {
					break
				}
				seenTokens++
				if seenTokens > int(count)+64 {
					badArr = true
					if err := p.drainArray(); err != nil {
						return err
					}
					break
				}
				if t.kind == cmapHex {
					if uint64(len(vals)) < count {
						vals = append(vals, t.hex)
					} else {
						badArr = true
					}
				}
			}
			if badArr || uint64(len(vals)) != count {
				continue
			}
			for k, rb := range vals {
				s, ok := decodeCMapUTF16(rb)
				if !ok {
					continue
				}
				code := encodeCMapCode(lo+uint32(k), width)
				cm.m[string(code)] = s
				cm.widths[width] = struct{}{}
			}
		default:
			// malformed destination token
		}
	}
}

func (d *pdfDoc) parseCMap(data []byte) (*pdfCMap, error) {
	cm := &pdfCMap{m: make(map[string]string), widths: make(map[int]struct{})}
	p := &pdfCMapParser{doc: d, data: data}
	for {
		tok, err := p.next()
		if err != nil {
			if pdfIsCtxErr(err) {
				return nil, err
			}
			return cm, nil
		}
		if tok.kind == cmapEOF {
			break
		}
		if tok.kind != cmapWord {
			continue
		}
		var berr error
		switch tok.word {
		case "begincodespacerange":
			berr = p.parseCodeSpaceRanges(cm)
		case "beginbfchar":
			berr = p.parseBFChars(cm)
		case "beginbfrange":
			berr = p.parseBFRanges(cm)
		}
		if berr != nil {
			if pdfIsCtxErr(berr) {
				return nil, berr
			}
			return cm, nil
		}
	}
	return cm, nil
}

func (d *pdfDoc) loadPageFonts(page pdfPage) (map[string]*pdfFontInfo, error) {
	fonts := make(map[string]*pdfFontInfo, 4)
	if page.resources == nil {
		return fonts, nil
	}
	fontDict := d.resolveDict(page.resources["Font"])
	if fontDict == nil {
		return fonts, nil
	}
	n := 0
	for name, val := range fontDict {
		if n >= maxPDFFonts {
			break
		}
		n++
		fd := d.resolveDict(val)
		if fd == nil {
			continue
		}
		fi := &pdfFontInfo{}
		if tu, ok := fd["ToUnicode"]; ok {
			if st, ok := d.resolve(tu).(*pdfStreamObj); ok && st != nil {
				if cached, exists := d.cmapCache[st.start]; exists {
					fi.cmap = cached
				} else {
					payload, derr := d.decodeStream(st)
					if derr != nil {
						if pdfIsAbort(derr) {
							return fonts, derr
						}
					}
					if payload != nil {
						cm, cerr := d.parseCMap(payload)
						if cerr != nil {
							if pdfIsCtxErr(cerr) {
								return nil, cerr
							}
						}
						if cm != nil {
							fi.cmap = cm
							if d.cmapCache != nil {
								d.cmapCache[st.start] = cm
							}
						}
					}
				}
			}
		}
		fonts[name] = fi
	}
	return fonts, nil
}

func (d *pdfDoc) pageContents(page pdfPage) ([]*pdfStreamObj, error) {
	val, ok := page.dict["Contents"]
	if !ok || val == nil {
		return nil, nil
	}
	var out []*pdfStreamObj
	var collect func(v any, depth int) error
	collect = func(v any, depth int) error {
		if depth > 8 {
			return nil
		}
		if err := d.tick(); err != nil {
			return err
		}
		rv := d.resolve(v)
		switch x := rv.(type) {
		case *pdfStreamObj:
			if x != nil && len(out) < maxPDFStreams {
				out = append(out, x)
			}
		case pdfArray:
			for _, el := range x {
				if err := collect(el, depth+1); err != nil {
					return err
				}
				if len(out) >= maxPDFStreams {
					return nil
				}
			}
		}
		return nil
	}
	if err := collect(val, 0); err != nil {
		if pdfIsAbort(err) {
			return out, err
		}
		return out, nil
	}
	return out, nil
}

// ---- content stream extraction ----

type pdfContentState struct {
	fonts      map[string]*pdfFontInfo
	activeFont *pdfFontInfo
}

type pdfTextSink struct {
	b       strings.Builder
	last    byte
	hasLast bool
	pending []string
	runes   int
	full    bool
}

func (s *pdfTextSink) flush(newline bool) {
	if len(s.pending) == 0 {
		return
	}
	if newline && s.hasLast && s.last != '\n' {
		s.b.WriteByte('\n')
		s.last = '\n'
		s.runes++
	}
	for _, part := range s.pending {
		if part == "" {
			continue
		}
		s.b.WriteString(part)
		s.last = part[len(part)-1]
		s.hasLast = true
		s.runes += utf8.RuneCountInString(part)
	}
	s.pending = s.pending[:0]
}

func (s *pdfTextSink) resetPending() {
	s.pending = s.pending[:0]
}

func (s *pdfTextSink) writeNewline() {
	if !s.hasLast || s.last == '\n' {
		return
	}
	s.b.WriteByte('\n')
	s.last = '\n'
	s.hasLast = true
	s.runes++
}

func decodeContentPDFString(raw []byte, isHex bool, font *pdfFontInfo) string {
	if font != nil && font.cmap != nil && len(font.cmap.m) > 0 {
		if s := font.cmap.decodeText(raw); s != "" {
			return s
		}
		if len(raw) >= 2 && ((raw[0] == 0xFE && raw[1] == 0xFF) || (raw[0] == 0xFF && raw[1] == 0xFE)) {
			return decodePDFString(raw, isHex)
		}
		return ""
	}
	return decodePDFString(raw, isHex)
}

func decodePDFName(s string) string {
	if !strings.Contains(s, "#") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i+2 < len(s) {
			hi, ok1 := hexNibble(s[i+1])
			lo, ok2 := hexNibble(s[i+2])
			if ok1 && ok2 {
				b.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func appendPDFContentByte(out *[]byte, c byte) {
	if len(*out) < maxPDFContentString {
		*out = append(*out, c)
	}
}

func (d *pdfDoc) parsePDFLiteralStringCtx(s []byte, i int) ([]byte, int, error) {
	var out []byte
	depth := 1
	iter := 0
	for i < len(s) {
		iter++
		if iter&0x7f == 0 {
			if err := d.tick(); err != nil {
				return out, i, err
			}
		}
		c := s[i]
		if c == '\\' {
			i++
			if i >= len(s) {
				break
			}
			esc := s[i]
			switch esc {
			case 'n':
				appendPDFContentByte(&out, '\n')
				i++
			case 'r':
				appendPDFContentByte(&out, '\r')
				i++
			case 't':
				appendPDFContentByte(&out, '\t')
				i++
			case 'b':
				appendPDFContentByte(&out, '\b')
				i++
			case 'f':
				appendPDFContentByte(&out, '\f')
				i++
			case '(', ')', '\\':
				appendPDFContentByte(&out, esc)
				i++
			case '\r':
				i++
				if i < len(s) && s[i] == '\n' {
					i++
				}
			case '\n':
				i++
			default:
				if esc >= '0' && esc <= '7' {
					val := 0
					count := 0
					for i < len(s) && count < 3 && s[i] >= '0' && s[i] <= '7' {
						val = val*8 + int(s[i]-'0')
						i++
						count++
					}
					appendPDFContentByte(&out, byte(val))
				} else {
					appendPDFContentByte(&out, esc)
					i++
				}
			}
			continue
		}
		if c == '(' {
			depth++
			appendPDFContentByte(&out, c)
			i++
			continue
		}
		if c == ')' {
			depth--
			i++
			if depth == 0 {
				return out, i, nil
			}
			appendPDFContentByte(&out, c)
			continue
		}
		appendPDFContentByte(&out, c)
		i++
	}
	return out, i, nil
}

func (d *pdfDoc) parsePDFHexStringCtx(s []byte, i int) ([]byte, int, error) {
	out := make([]byte, 0, 32)
	var hi byte
	haveHi := false
	iter := 0
	for i < len(s) {
		iter++
		if iter&0x7f == 0 {
			if err := d.tick(); err != nil {
				return out, i, err
			}
		}
		c := s[i]
		i++
		if c == '>' {
			break
		}
		if isPDFWhitespace(c) {
			continue
		}
		n, ok := hexNibble(c)
		if !ok {
			continue
		}
		if !haveHi {
			hi = n
			haveHi = true
			continue
		}
		if len(out) < maxPDFContentString {
			out = append(out, hi<<4|n)
		}
		haveHi = false
	}
	if haveHi && len(out) < maxPDFContentString {
		out = append(out, hi<<4)
	}
	return out, i, nil
}

func (d *pdfDoc) extractContentText(s []byte, state *pdfContentState, maxRunes int) (string, error) {
	sink := &pdfTextSink{pending: make([]string, 0, 8)}
	lastName := ""
	var activeFont *pdfFontInfo
	if state != nil {
		activeFont = state.activeFont
	}
	iter := 0
	i := 0
	for i < len(s) {
		iter++
		if iter&0x7f == 0 {
			if err := d.tick(); err != nil {
				if pdfIsCtxErr(err) {
					return "", err
				}
				return strings.TrimSpace(sink.b.String()), err
			}
		}
		if sink.b.Len() > maxPDFTextBytes || sink.full {
			break
		}
		c := s[i]
		switch {
		case isPDFWhitespace(c):
			i++
		case c == '%':
			for i < len(s) && s[i] != '\n' && s[i] != '\r' {
				i++
				iter++
				if iter&0x7f == 0 {
					if err := d.tick(); err != nil {
						if pdfIsCtxErr(err) {
							return "", err
						}
						return strings.TrimSpace(sink.b.String()), err
					}
				}
			}
		case c == '(':
			raw, next, err := d.parsePDFLiteralStringCtx(s, i+1)
			if err != nil {
				if pdfIsCtxErr(err) {
					return "", err
				}
				return strings.TrimSpace(sink.b.String()), err
			}
			i = next
			sink.pending = append(sink.pending, decodeContentPDFString(raw, false, activeFont))
		case c == '<':
			if i+1 < len(s) && s[i+1] == '<' {
				i += 2
				continue
			}
			raw, next, err := d.parsePDFHexStringCtx(s, i+1)
			if err != nil {
				if pdfIsCtxErr(err) {
					return "", err
				}
				return strings.TrimSpace(sink.b.String()), err
			}
			i = next
			sink.pending = append(sink.pending, decodeContentPDFString(raw, true, activeFont))
		case c == '>' || c == '[' || c == ']' || c == '{' || c == '}':
			i++
		case c == '/':
			i++
			start := i
			for i < len(s) && !isPDFDelimiter(s[i]) && !isPDFWhitespace(s[i]) {
				i++
				iter++
				if iter&0x7f == 0 {
					if err := d.tick(); err != nil {
						if pdfIsCtxErr(err) {
							return "", err
						}
						return strings.TrimSpace(sink.b.String()), err
					}
				}
			}
			lastName = decodePDFName(string(s[start:i]))
			sink.resetPending()
		default:
			start := i
			for i < len(s) && !isPDFDelimiter(s[i]) && !isPDFWhitespace(s[i]) {
				i++
				iter++
				if iter&0x7f == 0 {
					if err := d.tick(); err != nil {
						if pdfIsCtxErr(err) {
							return "", err
						}
						return strings.TrimSpace(sink.b.String()), err
					}
				}
			}
			if i == start {
				i++
				continue
			}
			token := string(s[start:i])
			if isPDFNumber(token) {
				continue
			}
			switch token {
			case "Tj", "TJ":
				sink.flush(false)
			case "'", "\"":
				sink.flush(true)
			case "T*", "ET":
				sink.resetPending()
				sink.writeNewline()
			case "Tf":
				if state != nil {
					state.activeFont = state.fonts[lastName]
					activeFont = state.activeFont
				}
				sink.resetPending()
			default:
				sink.resetPending()
			}
		}
		if len(sink.pending) >= 256 {
			sink.flush(false)
		}
		if maxRunes > 0 && sink.runes >= maxRunes {
			sink.flush(false)
			sink.full = true
		}
	}
	if state != nil {
		state.activeFont = activeFont
	}
	out := strings.TrimSpace(sink.b.String())
	if maxRunes > 0 {
		if r := []rune(out); len(r) > maxRunes {
			out = strings.TrimSpace(string(r[:maxRunes]))
		}
	}
	return out, nil
}

// ---- page extraction ----

func appendPDFText(out *strings.Builder, text string) {
	if out.Len() > 0 {
		out.WriteByte('\n')
	}
	out.WriteString(text)
}

func (d *pdfDoc) extractPage(page pdfPage, maxRunes int) (string, error) {
	if err := d.ctx.Err(); err != nil {
		return "", err
	}
	fonts, ferr := d.loadPageFonts(page)
	if ferr != nil {
		if pdfIsAbort(ferr) {
			return "", ferr
		}
	}
	streams, serr := d.pageContents(page)
	if serr != nil {
		if pdfIsAbort(serr) {
			return "", serr
		}
	}
	state := &pdfContentState{fonts: fonts}
	var out strings.Builder
	collected := 0
	for _, st := range streams {
		if err := d.ctx.Err(); err != nil {
			return out.String(), err
		}
		rem := 0
		if maxRunes > 0 {
			rem = maxRunes - collected
			if rem <= 0 {
				break
			}
		}
		decoded, derr := d.decodeStream(st)
		if derr != nil {
			if pdfIsCtxErr(derr) || errors.Is(derr, errPDFStopped) {
				return out.String(), derr
			}
		}
		if decoded == nil {
			continue
		}
		text, terr := d.extractContentText(decoded, state, rem)
		if terr != nil {
			if text != "" {
				appendPDFText(&out, text)
				collected += utf8.RuneCountInString(text) + 1
			}
			if pdfIsCtxErr(terr) || errors.Is(terr, errPDFStopped) {
				return out.String(), terr
			}
			continue
		}
		if text != "" {
			appendPDFText(&out, text)
			collected += utf8.RuneCountInString(text) + 1
		}
		if maxRunes > 0 && collected >= maxRunes {
			break
		}
		if out.Len() > maxPDFTextBytes {
			break
		}
	}
	return out.String(), nil
}

func (d *pdfDoc) extractLinear(targetRunes int) (string, error) {
	type ent struct {
		pos int
		st  *pdfStreamObj
	}
	streams := make([]ent, 0, len(d.objects))
	for _, e := range d.objects {
		st, ok := e.value.(*pdfStreamObj)
		if !ok || st == nil {
			continue
		}
		typ, _ := st.dict["Type"].(pdfName)
		sub, _ := st.dict["Subtype"].(pdfName)
		if typ == "ObjStm" || typ == "XRef" || sub == "Image" {
			continue
		}
		streams = append(streams, ent{pos: e.pos, st: st})
	}
	sort.Slice(streams, func(i, j int) bool { return streams[i].pos < streams[j].pos })
	state := &pdfContentState{}
	var out strings.Builder
	collected := 0
	textStreams := 0
	for _, ent := range streams {
		if textStreams >= maxPDFPages || d.streams >= maxPDFStreams {
			break
		}
		if err := d.ctx.Err(); err != nil {
			return out.String(), err
		}
		decoded, derr := d.decodeStream(ent.st)
		if derr != nil {
			if pdfIsCtxErr(derr) {
				return out.String(), derr
			}
			if errors.Is(derr, errPDFStopped) {
				break
			}
			continue
		}
		if decoded == nil {
			continue
		}
		rem := 0
		if targetRunes > 0 {
			rem = targetRunes - collected
			if rem <= 0 {
				break
			}
		}
		text, terr := d.extractContentText(decoded, state, rem)
		if terr != nil {
			if text != "" {
				appendPDFText(&out, text)
				collected += utf8.RuneCountInString(text) + 1
				textStreams++
			}
			if pdfIsCtxErr(terr) {
				return out.String(), terr
			}
			break
		}
		if strings.TrimSpace(text) != "" {
			appendPDFText(&out, text)
			collected += utf8.RuneCountInString(text) + 1
			textStreams++
			if targetRunes > 0 && collected >= targetRunes {
				break
			}
			if out.Len() > maxPDFTextBytes {
				break
			}
		}
	}
	return out.String(), nil
}

func (d *pdfDoc) extract(targetRunes int) (string, error) {
	if err := d.scanObjects(); err != nil {
		if pdfIsCtxErr(err) {
			return "", err
		}
		// step budget exceeded: continue with whatever was parsed
	}
	if err := d.unpackObjectStreams(); err != nil {
		if pdfIsCtxErr(err) {
			return "", err
		}
	}
	pages, err := d.collectPages()
	if err != nil {
		if pdfIsCtxErr(err) {
			return "", err
		}
	}
	if len(pages) > 0 {
		// Active page tree: strictly isolate extraction to the first
		// maxPDFPages pages in tree order. Never fall back to raw scanning.
		if len(pages) > maxPDFPages {
			pages = pages[:maxPDFPages]
		}
		var out strings.Builder
		collected := 0
		for _, page := range pages {
			if err := d.ctx.Err(); err != nil {
				return "", err
			}
			if collected >= targetRunes {
				break
			}
			text, perr := d.extractPage(page, targetRunes-collected)
			if perr != nil {
				if text != "" {
					appendPDFText(&out, text)
					collected += utf8.RuneCountInString(text) + 1
				}
				if pdfIsCtxErr(perr) {
					return "", perr
				}
				break
			}
			if text != "" {
				appendPDFText(&out, text)
				collected += utf8.RuneCountInString(text) + 1
			}
			if out.Len() > maxPDFTextBytes {
				break
			}
		}
		return out.String(), nil
	}
	return d.extractLinear(targetRunes)
}

func extractPDFText(ctx context.Context, data []byte, targetRunes int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", ErrAttachmentUnreadable
	}
	if encryptedPDFRe.Match(data) {
		return "", ErrAttachmentUnreadable
	}
	if targetRunes <= 0 {
		targetRunes = minAttachmentTargetRunes
	}
	doc := &pdfDoc{
		ctx:         ctx,
		data:        data,
		budgetBytes: maxZipEntryBytes,
		objects:     make(map[int]pdfObjEntry),
		cmapCache:   make(map[int]*pdfCMap),
	}
	text, err := doc.extract(targetRunes)
	if err != nil {
		if pdfIsCtxErr(err) {
			return "", err
		}
		return "", ErrAttachmentUnreadable
	}
	text = normalizeExtractedText(text)
	if strings.TrimSpace(text) == "" {
		return "", ErrAttachmentUnreadable
	}
	return text, nil
}

// ---- decoding helpers ----

var pdfDocDifferences = map[byte]rune{
	0x80: 0x2022, 0x81: 0x2020, 0x82: 0x2021, 0x83: 0x2026,
	0x84: 0x2014, 0x85: 0x2013, 0x86: 0x0192, 0x87: 0x2044,
	0x88: 0x2039, 0x89: 0x203a, 0x8a: 0x2212, 0x8b: 0x2030,
	0x8c: 0x201e, 0x8d: 0x201c, 0x8e: 0x201d, 0x8f: 0x2018,
	0x90: 0x2019, 0x91: 0x201a, 0x92: 0x2122, 0x93: 0xfb01,
	0x94: 0xfb02, 0x95: 0x0141, 0x96: 0x0152, 0x97: 0x0160,
	0x98: 0x0178, 0x99: 0x017d, 0x9a: 0x0131, 0x9b: 0x0142,
	0x9c: 0x0153, 0x9d: 0x0161, 0x9e: 0x017e, 0xa0: 0x20ac,
}

func decodePDFDocEncoding(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, c := range raw {
		if c < 0x80 {
			b.WriteRune(rune(c))
			continue
		}
		if r, ok := pdfDocDifferences[c]; ok {
			b.WriteRune(r)
			continue
		}
		if c == 0x9f || c == 0xad {
			continue
		}
		b.WriteRune(rune(c))
	}
	return b.String()
}

func decodeUTF16(raw []byte, bigEndian bool) (string, bool) {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return "", false
	}
	u := make([]uint16, 0, len(raw)/2)
	for i := 0; i < len(raw); i += 2 {
		if bigEndian {
			u = append(u, uint16(raw[i])<<8|uint16(raw[i+1]))
		} else {
			u = append(u, uint16(raw[i+1])<<8|uint16(raw[i]))
		}
	}
	decoded := utf16.Decode(u)
	for _, r := range decoded {
		if r == utf8.RuneError {
			return "", false
		}
		if !unicode.IsPrint(r) && !unicode.IsSpace(r) {
			return "", false
		}
	}
	return string(decoded), true
}

func decodePDFString(raw []byte, isHex bool) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		if s, ok := decodeUTF16(raw[2:], true); ok {
			return s
		}
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		if s, ok := decodeUTF16(raw[2:], false); ok {
			return s
		}
	}
	if utf8.Valid(raw) && !bytes.ContainsRune(raw, 0) {
		hasNonASCII := false
		for _, c := range raw {
			if c >= 0x80 {
				hasNonASCII = true
				break
			}
		}
		if !hasNonASCII || utf8.RuneCount(raw) < len(raw) {
			return string(raw)
		}
	}
	if isHex && len(raw)%2 == 0 {
		if s, ok := decodeUTF16(raw, true); ok {
			return s
		}
	}
	return decodePDFDocEncoding(raw)
}

func isPDFDelimiter(c byte) bool {
	switch c {
	case 0, 9, 10, 12, 13, 32, '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

func isPDFNumber(token string) bool {
	if token == "" {
		return false
	}
	if token == "-" || token == "+" || token == "." {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '+' {
			continue
		}
		return false
	}
	return true
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// extractPDFContentText and the string helpers preserve the bounded
// content-stream tokenizer entry points used by internal callers/tests.
func extractPDFContentText(s []byte) string {
	d := &pdfDoc{ctx: context.Background(), budgetBytes: maxZipEntryBytes}
	text, _ := d.extractContentText(s, &pdfContentState{}, 0)
	return text
}

func parsePDFLiteralString(s []byte, i int) ([]byte, int) {
	d := &pdfDoc{ctx: context.Background(), budgetBytes: maxZipEntryBytes}
	out, next, _ := d.parsePDFLiteralStringCtx(s, i)
	return out, next
}

func parsePDFHexString(s []byte, i int) ([]byte, int) {
	d := &pdfDoc{ctx: context.Background(), budgetBytes: maxZipEntryBytes}
	out, next, _ := d.parsePDFHexStringCtx(s, i)
	return out, next
}
