package httpx

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
)

// DecodeJSON returns an HTTP error status or zero. The caller supplies the
// body limit and writes the endpoint's error response.
func DecodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) int {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return http.StatusUnsupportedMediaType
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil || decoder.Decode(new(any)) != io.EOF {
		return http.StatusBadRequest
	}
	return 0
}

func WriteJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	//nolint:errcheck // Callers pass JSON-encodable data, and the response status is already committed.
	_ = json.NewEncoder(w).Encode(data)
}
