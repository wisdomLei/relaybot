package media

import "strings"

type voiceXML struct {
	Length      string `xml:"length,attr"`
	VoiceLength string `xml:"voicelength,attr"`
	VoiceFormat string `xml:"voiceformat,attr"`
	CancelFlag  string `xml:"cancelflag,attr"`
	EndFlag     string `xml:"endflag,attr"`
	FromUser    string `xml:"fromusername,attr"`
	FromUserAlt string `xml:"fromusr,attr"`
}

// parseVoiceMessage recovers <voicemsg> metadata. The current message has no
// message id in its XML, so ID and NewID stay zero; a quote fills them from
// <refermsg>. An absent endflag means the recording finished normally.
func parseVoiceMessage(content string) *VoiceMeta {
	content = normalizeEmbeddedXML(content)
	if strings.TrimSpace(content) == "" {
		return nil
	}
	lower := strings.ToLower(content)
	var parsed voiceXML
	if !decodeElement(content, "voicemsg", &parsed) {
		if !strings.Contains(lower, "voicelength") &&
			!strings.Contains(lower, "voiceformat") &&
			!strings.Contains(lower, "<voicemsg") {
			return nil
		}
		parsed = voiceXML{
			Length:      attribute(content, "length"),
			VoiceLength: attribute(content, "voicelength"),
			VoiceFormat: attribute(content, "voiceformat"),
			CancelFlag:  attribute(content, "cancelflag"),
			EndFlag:     attribute(content, "endflag"),
			FromUser:    firstNonEmpty(attribute(content, "fromusername"), attribute(content, "fromusr")),
		}
	}
	// A self-closing element is decoded fine, but tolerate attributes the
	// decoder skipped.
	if parsed.Length == "" {
		parsed.Length = attribute(content, "length")
	}
	if parsed.VoiceLength == "" {
		parsed.VoiceLength = attribute(content, "voicelength")
	}
	if parsed.VoiceFormat == "" {
		parsed.VoiceFormat = attribute(content, "voiceformat")
	}
	if parsed.CancelFlag == "" {
		parsed.CancelFlag = attribute(content, "cancelflag")
	}
	if parsed.EndFlag == "" {
		parsed.EndFlag = attribute(content, "endflag")
	}

	return &VoiceMeta{
		Length:     parseUint(parsed.Length),
		DurationMS: parseUint(parsed.VoiceLength),
		Format:     int(parseUint(parsed.VoiceFormat)),
		CancelFlag: isTruthy(parsed.CancelFlag),
		EndFlag:    endFlagValue(parsed.EndFlag),
		FromUser:   firstNonEmpty(parsed.FromUser, parsed.FromUserAlt),
	}
}

func isTruthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// endFlagValue treats a missing endflag as true; only an explicit falsy value
// marks the voice as unfinished.
func endFlagValue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "false", "no":
		return false
	}
	return true
}
