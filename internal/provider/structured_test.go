package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/openai/openai-go/v4/responses"
	"google.golang.org/genai"
)

func TestOutputSchemaUnsupported(t *testing.T) {
	for _, err := range []error{
		&responses.Error{StatusCode: 400, Code: "unsupported_parameter", Param: "text.format"},
		&ResponsesEventError{Event: "response.failed", Message: "Unsupported parameter: 'text.format'"},
		&ResponsesEventError{Message: "Invalid parameter: 'response_format' of type 'json_schema' is not supported with this model."},
		&ResponsesEventError{Message: "This model does not support structured outputs"},
		&genai.APIError{Code: 400, Message: `Unknown name "responseJsonSchema" at 'generation_config'`},
	} {
		if !OutputSchemaUnsupported(err) {
			t.Errorf("missed schema rejection: %#v", err)
		}
	}
	for _, err := range []error{
		nil, context.DeadlineExceeded, context.Canceled, errors.New("unsupported response_format"),
		&responses.Error{StatusCode: 403, Message: "json_schema is unsupported"},
		&responses.Error{StatusCode: 400, Code: "invalid_json_schema", Message: "json_schema is unsupported"},
		&ResponsesEventError{Type: "authentication_error", Message: "json_schema is unsupported"},
		&ResponsesEventError{Type: "invalid_request_error", Code: "upstream_error"},
		&ResponsesEventError{Message: "unsupported setting when using response_format"},
		&genai.APIError{Code: 429, Message: "responseJsonSchema is not supported"},
	} {
		if OutputSchemaUnsupported(err) {
			t.Errorf("unsafe fallback: %#v", err)
		}
	}
}
