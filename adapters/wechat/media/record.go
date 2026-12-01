package media

import (
	"encoding/xml"
	"fmt"
	"strings"
)

const (
	recordMaxItems = 100
	recordMaxBytes = 20 << 10
)

type recordInfoXML struct {
	Title      string            `xml:"title"`
	Desc       string            `xml:"desc"`
	IsChatRoom int               `xml:"isChatRoom"`
	DataList   recordDataListXML `xml:"datalist"`
}

type recordDataListXML struct {
	Count int                 `xml:"count,attr"`
	Items []recordDataItemXML `xml:"dataitem"`
}

type recordDataItemXML struct {
	DataType   int    `xml:"datatype,attr"`
	TypeElem   int    `xml:"datatype"`
	DataDesc   string `xml:"datadesc"`
	SourceName string `xml:"sourcename"`
	SourceTime string `xml:"sourcetime"`
	Inner      string `xml:",innerxml"`
}

// recordImageFields covers the shapes WeChat uses for an image entry inside a
// merged record. Current 4.x clients write the CDN ids and keys as element
// text (cdndataurl/cdndatakey plus a thumbnail pair); older payloads nest a
// complete <img> element or repeat the ids under <group>.
type recordImageFields struct {
	DataURL     string              `xml:"cdndataurl"`
	DataKey     string              `xml:"cdndatakey"`
	BigURL      string              `xml:"cdnbigimgurl"`
	MidURL      string              `xml:"cdnmidimgurl"`
	ThumbURL    string              `xml:"cdnthumburl"`
	AesKey      string              `xml:"aeskey"`
	BigKey      string              `xml:"cdnbigimgaeskey"`
	MidKey      string              `xml:"cdnmidimgaeskey"`
	ThumbKey    string              `xml:"cdnthumbkey"`
	ThumbAesKey string              `xml:"cdnthumbaeskey"`
	DataSize    uint64              `xml:"datasize"`
	BigSize     uint64              `xml:"cdnbigimgsize"`
	Length      uint64              `xml:"length"`
	FullMD5     string              `xml:"fullmd5"`
	BigMD5      string              `xml:"cdnbigimgmd5"`
	Width       int                 `xml:"cdnbigimgwidth"`
	Height      int                 `xml:"cdnbigimgheight"`
	ThumbWidth  int                 `xml:"thumbwidth"`
	ThumbHeight int                 `xml:"thumbheight"`
	Group       recordImageGroupXML `xml:"group"`
}

type recordImageGroupXML struct {
	FileID      string `xml:"fileid"`
	MidFileID   string `xml:"midfileid"`
	ThumbFileID string `xml:"thumbfileid"`
	Key         string `xml:"key"`
	FileSize    uint64 `xml:"filesize"`
	FileMD5     string `xml:"filemd5"`
}

// appRecordItemXML covers both <recorditem><recordinfo>...</recordinfo></recorditem>
// and the flatter <recorditem><title/><datalist/></recorditem> shape.
type appRecordItemXML struct {
	Title      string            `xml:"title"`
	Desc       string            `xml:"desc"`
	RecordInfo recordInfoXML     `xml:"recordinfo"`
	DataList   recordDataListXML `xml:"datalist"`
	// Inner keeps a CDATA-wrapped <recordinfo> that encoding/xml otherwise
	// leaves as character data.
	Inner string `xml:",innerxml"`
}

func recordFromContent(content string) *Record {
	return recordFromContentDepth(content, 0)
}

func recordFromContentDepth(content string, depth int) *Record {
	content = normalizeEmbeddedXML(content)
	if strings.TrimSpace(content) == "" {
		return nil
	}

	var info recordInfoXML
	if decodeElement(content, "recordinfo", &info) {
		return describeRecordDepth(info, depth)
	}

	var wrapper appRecordItemXML
	if decodeElement(content, "recorditem", &wrapper) {
		if emptyRecordItem(wrapper) {
			// Real type 19 payloads sometimes wrap the whole <recordinfo> in
			// CDATA, which lands in Inner rather than the decoded fields.
			inner := strings.TrimSpace(stripCDATA(wrapper.Inner))
			if inner != "" && inner != strings.TrimSpace(content) {
				if record := recordFromContentDepth(inner, depth); record != nil {
					return record
				}
			}
			return nil
		}
		merged := wrapper.RecordInfo
		if strings.TrimSpace(merged.Title) == "" {
			merged.Title = wrapper.Title
		}
		if strings.TrimSpace(merged.Desc) == "" {
			merged.Desc = wrapper.Desc
		}
		if len(merged.DataList.Items) == 0 {
			merged.DataList = wrapper.DataList
		}
		return describeRecordDepth(merged, depth)
	}

	// Tolerate malformed XML by falling back to the first matching fragment.
	if element := findElement(content, "recordinfo"); element != "" {
		if err := xml.Unmarshal([]byte(element), &info); err == nil {
			return describeRecordDepth(info, depth)
		}
	}
	return nil
}

func describeRecord(info recordInfoXML) *Record {
	return describeRecordDepth(info, 0)
}

func describeRecordDepth(info recordInfoXML, depth int) *Record {
	record := &Record{
		Title:   strings.TrimSpace(info.Title),
		Desc:    strings.TrimSpace(info.Desc),
		Count:   info.DataList.Count,
		HasData: len(info.DataList.Items) > 0,
	}
	if record.Count < len(info.DataList.Items) {
		record.Count = len(info.DataList.Items)
	}
	record.Items = make([]RecordItem, 0, len(info.DataList.Items))
	for _, item := range info.DataList.Items {
		dataType := item.DataType
		if dataType == 0 {
			dataType = item.TypeElem
		}
		recordItem := RecordItem{
			Type:   dataType,
			Text:   strings.TrimSpace(cleanReadable(item.DataDesc)),
			Sender: strings.TrimSpace(item.SourceName),
			Time:   strings.TrimSpace(item.SourceTime),
		}
		if dataType == 2 {
			recordItem.Image = recordImageFromItem(item.Inner)
		}
		// Only one nested level is parsed; deeper records are shown as a
		// header without being expanded.
		if depth < 1 && strings.TrimSpace(item.Inner) != "" {
			recordItem.nested = recordFromContentDepth(item.Inner, depth+1)
		}
		record.Items = append(record.Items, recordItem)
	}
	return record
}

// Images returns the image entries embedded in a record, in render order:
// top-level items first, then the items of a one-level nested record. Entries
// whose record copy carries no download identifiers are skipped.
func (r *Record) Images() []*Image {
	if r == nil {
		return nil
	}
	var images []*Image
	var walk func(*Record)
	walk = func(record *Record) {
		if record == nil {
			return
		}
		for _, item := range record.Items {
			if item.Image != nil {
				images = append(images, item.Image)
			}
			if item.nested != nil {
				walk(item.nested)
			}
		}
	}
	walk(r)
	return images
}

// recordImageFromItem extracts one image entry's CDN metadata. The record's
// raw XML stays inside the media package: only the download identifiers and
// sizes are returned.
func recordImageFromItem(inner string) *Image {
	inner = normalizeEmbeddedXML(inner)
	if strings.TrimSpace(inner) == "" {
		return nil
	}
	var fields recordImageFields
	// The dataitem's inner XML has no single root, so wrap it before decoding.
	// A malformed fragment is tolerated: whatever decoded before the error is
	// still usable, and the <img> fallback below covers older payloads.
	_ = xml.Unmarshal([]byte("<record>"+inner+"</record>"), &fields)

	image := &Image{
		URL:         firstNonEmpty(httpImageURL(fields.DataURL), httpImageURL(fields.BigURL), httpImageURL(fields.MidURL)),
		ThumbURL:    httpImageURL(fields.ThumbURL),
		ThumbFileID: cdnFileID(fields.ThumbURL),
		ThumbKey:    firstNonEmpty(fields.ThumbKey, fields.ThumbAesKey),
		MD5:         firstNonEmpty(fields.FullMD5, fields.BigMD5),
		Size:        firstNonZero(fields.DataSize, fields.BigSize, fields.Length),
		Width:       firstNonZeroInt(fields.Width, fields.ThumbWidth),
		Height:      firstNonZeroInt(fields.Height, fields.ThumbHeight),
	}
	image.FileID, image.Key = recordFilePair(
		recordFileCandidate{cdnFileID(fields.DataURL), firstNonEmpty(fields.DataKey, fields.AesKey)},
		recordFileCandidate{cdnFileID(fields.BigURL), firstNonEmpty(fields.BigKey, fields.AesKey)},
		recordFileCandidate{cdnFileID(fields.MidURL), firstNonEmpty(fields.MidKey, fields.AesKey)},
		recordFileCandidate{cdnFileID(fields.Group.FileID), fields.Group.Key},
		recordFileCandidate{cdnFileID(fields.Group.MidFileID), fields.Group.Key},
	)
	if image.ThumbFileID == "" {
		image.ThumbFileID = cdnFileID(fields.Group.ThumbFileID)
		if image.ThumbFileID != "" {
			image.ThumbKey = fields.Group.Key
		}
	}
	if image.ThumbFileID != "" && image.ThumbKey == "" && image.FileID == "" {
		// Old records keep one aeskey for the only media variant they carry.
		image.ThumbKey = fields.AesKey
	}
	if image.Size == 0 {
		image.Size = fields.Group.FileSize
	}
	if image.MD5 == "" {
		image.MD5 = fields.Group.FileMD5
	}
	if embedded := extractImage(inner); embedded != nil {
		fillImageMetadata(image, embedded)
	}
	if image.URL == "" && image.ThumbURL == "" && image.FileID == "" && image.ThumbFileID == "" {
		return nil
	}
	return image
}

type recordFileCandidate struct {
	id  string
	key string
}

// recordFilePair returns the first candidate whose id and key are both set, so
// an id is never paired with a key from a different media variant.
func recordFilePair(candidates ...recordFileCandidate) (string, string) {
	for _, candidate := range candidates {
		if candidate.id != "" && candidate.key != "" {
			return candidate.id, candidate.key
		}
	}
	return "", ""
}

// fillImageMetadata fills only the empty fields of target, never replacing a
// value that came from the more explicit record fields.
func fillImageMetadata(target, source *Image) {
	if target == nil || source == nil {
		return
	}
	if target.URL == "" {
		target.URL = source.URL
	}
	if target.ThumbURL == "" {
		target.ThumbURL = source.ThumbURL
	}
	if target.FileID == "" {
		target.FileID = source.FileID
	}
	if target.Key == "" {
		target.Key = source.Key
	}
	if target.ThumbFileID == "" {
		target.ThumbFileID = source.ThumbFileID
	}
	if target.ThumbKey == "" {
		target.ThumbKey = source.ThumbKey
	}
	if target.MD5 == "" {
		target.MD5 = source.MD5
	}
	if target.Size == 0 {
		target.Size = source.Size
	}
	if target.Width == 0 {
		target.Width = source.Width
	}
	if target.Height == 0 {
		target.Height = source.Height
	}
}

func emptyRecordItem(wrapper appRecordItemXML) bool {
	return strings.TrimSpace(wrapper.Title) == "" &&
		strings.TrimSpace(wrapper.Desc) == "" &&
		strings.TrimSpace(wrapper.RecordInfo.Title) == "" &&
		strings.TrimSpace(wrapper.RecordInfo.Desc) == "" &&
		len(wrapper.RecordInfo.DataList.Items) == 0 &&
		wrapper.RecordInfo.DataList.Count == 0 &&
		len(wrapper.DataList.Items) == 0 &&
		wrapper.DataList.Count == 0
}

func recordCount(record *Record) int {
	if record == nil {
		return 0
	}
	if record.Count > 0 {
		return record.Count
	}
	return len(record.Items)
}

// recordHeader is the compact placeholder used both for the current message
// and for a nested record inside an expanded one.
func recordHeader(record *Record) string {
	if record == nil {
		return "[聊天记录]"
	}
	count := recordCount(record)
	title := strings.TrimSpace(record.Title)
	if title == "" {
		if count == 0 {
			return "[聊天记录]"
		}
		title = "聊天记录"
	}
	if count == 0 {
		return "[聊天记录] " + title
	}
	return fmt.Sprintf("[聊天记录] %s（%d条）", title, count)
}

func recordItemText(item RecordItem) string {
	if item.nested != nil {
		return recordHeader(item.nested)
	}
	switch item.Type {
	case 2:
		return "[图片]"
	case 4:
		return "[视频]"
	default:
		return strings.TrimSpace(item.Text)
	}
}

func recordLinePrefix(item RecordItem) string {
	time := formatRecordTime(item.Time)
	sender := strings.TrimSpace(item.Sender)
	prefix := time
	if sender != "" {
		if prefix != "" {
			prefix += " "
		}
		prefix += sender + "："
	}
	if prefix == "" {
		return ""
	}
	if !strings.HasSuffix(prefix, "：") {
		prefix += " "
	}
	return prefix
}

func recordItemLines(item RecordItem, indent string) []string {
	lines := []string{indent + "- " + recordLinePrefix(item) + recordItemText(item)}
	if item.nested == nil {
		return lines
	}
	if item.nested.HasData {
		for _, child := range item.nested.Items {
			// Nested items are rendered one level deep; a nested record inside
			// this one stays a header.
			lines = append(lines, indent+"  - "+recordLinePrefix(child)+recordItemText(child))
		}
		return lines
	}
	if desc := strings.TrimSpace(item.nested.Desc); desc != "" {
		lines = append(lines, indent+"  "+desc)
	}
	return lines
}

func expandRecordItems(record *Record) string {
	if record == nil || len(record.Items) == 0 {
		return ""
	}
	lines := make([]string, 0, len(record.Items))
	used := 0
	omitted := 0
	for index, item := range record.Items {
		if index >= recordMaxItems {
			omitted = len(record.Items) - index
			break
		}
		itemLines := recordItemLines(item, "")
		size := lineBytes(itemLines)
		if used+size > recordMaxBytes {
			omitted = len(record.Items) - index
			break
		}
		used += size
		lines = append(lines, itemLines...)
	}
	result := strings.Join(lines, "\n")
	if omitted > 0 {
		if result != "" {
			result += "\n"
		}
		result += fmt.Sprintf("…（已省略 %d 条）", omitted)
	}
	return result
}

func lineBytes(lines []string) int {
	total := 0
	for _, line := range lines {
		total += len(line) + 1
	}
	return total
}

func formatRecordTime(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if index := strings.IndexAny(value, "T "); index >= 0 && index+1 < len(value) {
		value = value[index+1:]
	}
	if len(value) >= 5 && value[2] == ':' {
		return value[:5]
	}
	return value
}
