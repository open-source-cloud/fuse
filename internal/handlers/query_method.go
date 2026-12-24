package handlers

import (
	"encoding/json"
	"mime"
	"net/http"

	"github.com/open-source-cloud/fuse/internal/dtos"
)

const (
	// MethodQuery is the HTTP method for a read whose question is in the body (RFC 10008)
	MethodQuery = "QUERY"
	// UnsupportedMediaType is the error code for a body that is not JSON
	UnsupportedMediaType = "UNSUPPORTED_MEDIA_TYPE"

	jsonMediaType = "application/json"
)

// QueryAsPost lets a route that reads with POST also answer QUERY. Web workers only know the older
// methods, so the request goes on as a POST. Unlike POST, QUERY needs a Content-Type.
func QueryAsPost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Query", jsonMediaType)
		if r.Method != MethodQuery {
			next.ServeHTTP(w, r)
			return
		}
		given := r.Header.Get("Content-Type")
		if given == "" {
			writeQueryError(w, http.StatusBadRequest, BadRequest, "a QUERY request needs a Content-Type: "+jsonMediaType)
			return
		}
		if media, _, err := mime.ParseMediaType(given); err != nil || media != jsonMediaType {
			writeQueryError(w, http.StatusUnsupportedMediaType, UnsupportedMediaType, "the body must be "+jsonMediaType)
			return
		}
		post := r.WithContext(r.Context())
		post.Method = http.MethodPost
		next.ServeHTTP(w, post)
	})
}

func writeQueryError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", jsonMediaType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(dtos.ErrorResponse{Message: message, Code: code, Fields: EmptyFields})
}
