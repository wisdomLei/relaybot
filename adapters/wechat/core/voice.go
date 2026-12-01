package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// transcribeVoiceMaxBody bounds the JSON envelope returned by the transcription
// endpoint. A successful payload is a short string, so 1 MiB is generous.
const transcribeVoiceMaxBody = 1 << 20

// TranscribeVoice asks Core to transcribe one WeChat voice message.
//
// size is the XML length attribute (body bytes), not voicelength. format is the
// XML voiceformat: 0=AMR, 1=SPEEX, 4=SILK. Pass a negative format to omit the
// query parameter and let Core default it to 0.
//
// Core returns code -104 ("协议响应异常：未识别到文字") when the voice could not
// be recognized; that is reported as an empty transcript with no error, just
// like a successful response whose data is empty.
func (c *Client) TranscribeVoice(ctx context.Context, id, newID uint64, size uint64, format int) (string, error) {
	if id == 0 && newID == 0 {
		return "", errors.New("transcribe voice needs a message id")
	}
	if size == 0 {
		return "", errors.New("transcribe voice needs a non-zero size")
	}
	query := url.Values{}
	if id != 0 {
		query.Set("id", strconv.FormatUint(id, 10))
	}
	if newID != 0 {
		query.Set("new_id", strconv.FormatUint(newID, 10))
	}
	query.Set("size", strconv.FormatUint(size, 10))
	if format >= 0 {
		query.Set("format", strconv.Itoa(format))
	}
	response, err := c.do(ctx, http.MethodGet, "/api/message/transcribe/voice?"+query.Encode(), nil, "application/json")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, transcribeVoiceMaxBody))
	if err != nil {
		return "", fmt.Errorf("read transcribe voice response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := decodeJSON(body, &envelope); err != nil {
		return "", fmt.Errorf("decode transcribe voice response: %w", err)
	}
	switch envelope.Code {
	case 0:
		text, err := transcribeVoiceText(envelope.Data)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(text), nil
	case -104:
		// Protocol response anomaly: no text recognized. Not a failure the
		// caller can act on, so surface it as an empty transcript.
		return "", nil
	default:
		return "", coreError(envelope.Code, envelope.Message)
	}
}

// downloadVoiceMaxBody bounds a voice download. WeChat voice bodies are small
// (kilobytes to a few megabytes), so 20 MiB is already generous.
const downloadVoiceMaxBody = 20 << 20

// DownloadVoice downloads the raw encoded voice body for one message. size is
// the XML length attribute (body bytes), not voicelength. The returned data is
// not transcoded: SILK/AMR bytes are returned exactly as Core produced them.
func (c *Client) DownloadVoice(ctx context.Context, id, newID, size uint64, name string) ([]byte, string, error) {
	if id == 0 && newID == 0 {
		return nil, "", errors.New("download voice needs a message id")
	}
	if size == 0 {
		return nil, "", errors.New("download voice needs a non-zero size")
	}
	query := url.Values{}
	if id != 0 {
		query.Set("id", strconv.FormatUint(id, 10))
	}
	if newID != 0 {
		query.Set("new_id", strconv.FormatUint(newID, 10))
	}
	query.Set("size", strconv.FormatUint(size, 10))
	if strings.TrimSpace(name) != "" {
		query.Set("name", name)
	}
	response, err := c.do(ctx, http.MethodGet, "/api/message/download/voice?"+query.Encode(), nil,
		"application/octet-stream,application/json")
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, downloadVoiceMaxBody+1))
	if err != nil {
		return nil, "", fmt.Errorf("read download voice response: %w", err)
	}
	if len(body) > downloadVoiceMaxBody {
		return nil, "", errors.New("voice is too large")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, "", fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	mediaType := strings.TrimSpace(response.Header.Get("Content-Type"))
	if mediaType == "" || strings.HasPrefix(mediaType, "application/json") {
		mediaType = "audio/silk"
	}
	return body, mediaType, nil
}

// transcribeVoiceText extracts the transcript string. An absent or null data
// field and an explicit empty string are both valid "nothing recognized"
// results; any other JSON type is a malformed response.
func transcribeVoiceText(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", fmt.Errorf("decode transcribe voice data: %w", err)
	}
	return text, nil
}
