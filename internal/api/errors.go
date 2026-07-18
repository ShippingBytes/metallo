package api

import "net/http"

// errorResponse is the body shape for every non-2xx JSON response.
type errorResponse struct {
	Error string `json:"error"`
}

// writeError writes a JSON {"error": msg} body with the given status.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorResponse{Error: msg})
}
