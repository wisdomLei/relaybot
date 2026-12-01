package devbridge

import (
	"net/http"

	"relaybot/adapters/golemplugin/devbridge/protocol"
)

// BridgeError is an HTTP-level error returned by the development bridge.
type BridgeError struct {
	Status    int
	Code      string
	Message   string
	Retryable bool
}

func (e *BridgeError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

func (e *BridgeError) toResponse() protocol.ErrorResponse {
	return protocol.ErrorResponse{Error: protocol.ErrorBody{
		Code: e.Code, Message: e.Message, Retryable: e.Retryable,
	}}
}

func errUnauthorized(message string) *BridgeError {
	return &BridgeError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: message}
}

func errForbidden(code, message string) *BridgeError {
	return &BridgeError{Status: http.StatusForbidden, Code: code, Message: message}
}

func errBadRequest(code, message string) *BridgeError {
	return &BridgeError{Status: http.StatusBadRequest, Code: code, Message: message}
}

func errNotFound(code, message string) *BridgeError {
	return &BridgeError{Status: http.StatusNotFound, Code: code, Message: message}
}

func errConflict(code, message string, retryable bool) *BridgeError {
	return &BridgeError{
		Status: http.StatusConflict, Code: code, Message: message, Retryable: retryable,
	}
}

func errPayloadTooLarge(message string) *BridgeError {
	return &BridgeError{
		Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large", Message: message,
	}
}

func errUnavailable(message string) *BridgeError {
	return &BridgeError{
		Status: http.StatusServiceUnavailable, Code: "unavailable", Message: message, Retryable: true,
	}
}
