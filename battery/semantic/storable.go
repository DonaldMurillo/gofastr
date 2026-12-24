package semantic

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/jsonstorable"
)

// InvalidDocumentTextError identifies a document field holding invalid UTF-8
// or a NUL byte.
type InvalidDocumentTextError struct {
	Field string
}

func (err *InvalidDocumentTextError) Error() string {
	return fmt.Sprintf("semantic: document %s must be valid UTF-8 without NUL bytes", err.Field)
}

type MetadataNumberRangeError struct{}

func (*MetadataNumberRangeError) Error() string {
	return "semantic: document metadata holds a number outside the range Postgres jsonb stores (131072 digits before the decimal point, 16383 after, exponent 1073741823)"
}

type InvalidQueryError struct {
	Reason string
}

func (err *InvalidQueryError) Error() string { return "semantic: " + err.Reason }

func validateQueryText(q Query) error {
	for _, field := range []struct{ name, value string }{
		{"text", q.Text},
		{"filter.source", q.Filter.Source},
		{"filter.kind", q.Filter.Kind},
	} {
		if !textsafe.Storable(field.value) {
			return &InvalidQueryError{Reason: "query " + field.name + " must be valid UTF-8 without NUL bytes"}
		}
	}
	if len(q.Filter.MetaMatch) == 0 {
		return nil
	}
	encoded, err := json.Marshal(q.Filter.MetaMatch)
	if err == nil {
		err = storableMetadataJSON(encoded)
	}
	if err != nil {
		return &InvalidQueryError{Reason: "query filter.meta_match holds a value no document metadata can: " + err.Error()}
	}
	return nil
}

func validateDocumentText(document Document) error {
	for _, field := range []struct{ name, value string }{
		{"id", document.ID},
		{"source", document.Source},
		{"text", document.Text},
		{"owner", document.Owner},
	} {
		if !textsafe.Storable(field.value) {
			return &InvalidDocumentTextError{Field: field.name}
		}
	}
	if raw, present := document.Metadata["kind"]; present {
		if kind, isString := raw.(string); !isString || !textsafe.Storable(kind) {
			return &InvalidDocumentTextError{Field: "metadata"}
		}
	}
	if len(document.Metadata) == 0 {
		return nil
	}
	encoded, err := json.Marshal(document.Metadata)
	if err != nil {
		return fmt.Errorf("semantic: document metadata cannot be encoded as JSON: %w", err)
	}
	return storableMetadataJSON(encoded)
}

func storableMetadataJSON(encoded []byte) error {
	err := jsonstorable.Check(encoded)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, jsonstorable.ErrNumber):
		return &MetadataNumberRangeError{}
	default:
		return &InvalidDocumentTextError{Field: "metadata"}
	}
}
