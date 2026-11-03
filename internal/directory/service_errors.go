package directory

import (
	"errors"
	"net/http"

	"github.com/misfitdev/floci-gws/internal/responsefields"
)

func unsupported(text string) error {
	return &apiError{status: http.StatusNotImplemented, reason: "notImplemented", text: "floci-gws: " + text, googleStatus: "UNIMPLEMENTED"}
}

func checkInputFields(body object, schema string, supported ...string) error {
	allowed := map[string]bool{}
	for _, field := range supported {
		allowed[field] = true
	}
	for field := range body {
		if !responsefields.KnownField(schema, field) {
			return bad("Unknown name \"" + field + "\"")
		}
		if len(supported) > 0 && !allowed[field] {
			return unsupported("request field is not implemented: " + field)
		}
	}
	return nil
}

// Cloud Identity and Sheets use the Google JSON mapping for google.rpc.Status.
// Directory and Groups Settings retain their separately observed error format.
func writeServiceError(w http.ResponseWriter, err error) {
	var ae *apiError
	if !errors.As(err, &ae) {
		ae = &apiError{status: 500, text: "internal error"}
	}
	status := ae.googleStatus
	if status == "" {
		switch ae.status {
		case 400:
			status = "INVALID_ARGUMENT"
		case 403:
			status = "PERMISSION_DENIED"
		case 404:
			status = "NOT_FOUND"
		case 409:
			status = "ALREADY_EXISTS"
		case 412:
			status = "FAILED_PRECONDITION"
		case 501:
			status = "UNIMPLEMENTED"
		default:
			status = "INTERNAL"
		}
	}
	writeJSON(w, ae.status, object{"error": object{"code": ae.status, "message": ae.text, "status": status}})
}
