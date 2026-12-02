// Package jsoncompat preserves the runtime's existing JSON byte and error
// contracts with native JSON and the standard library's V1 compatibility options.
package jsoncompat

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
)

// Keep the standard identities used by MCP request IDs and snapshot values.
type RawMessage = jsonv1.RawMessage
type Number = jsonv1.Number

func Marshal(value any) ([]byte, error) { return jsonv2.Marshal(value, jsonv1.DefaultOptionsV1()) }
func Unmarshal(data []byte, value any) error {
	return jsonv2.Unmarshal(data, value, jsonv1.DefaultOptionsV1())
}

// MarshalIndent implements only the runtime's empty-prefix, two-space format.
func MarshalIndent(value any) ([]byte, error) {
	data, err := Marshal(value)
	if err != nil {
		return nil, err
	}
	return indent(data)
}
func indent(data []byte) ([]byte, error) {
	return jsontext.AppendFormat(nil, data, jsonv1.ReportErrorsWithLegacySemantics(true), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true), jsontext.PreserveRawStrings(true), jsontext.Multiline(true), jsontext.WithIndent("  "))
}

// Encode and EncodeIndent implement a fresh, single-use Encoder.Encode: buffer
// the complete value, append one newline, and write once. As in V1, a short write
// with a nil error is accepted. No runtime caller reuses an encoder.
func Encode(writer io.Writer, value any) error       { return encode(writer, value, false) }
func EncodeIndent(writer io.Writer, value any) error { return encode(writer, value, true) }
func encode(writer io.Writer, value any, indented bool) error {
	data, err := Marshal(value)
	if err != nil {
		return err
	}
	if indented {
		data, err = indent(data)
		if err != nil {
			return err
		}
	}
	_, err = writer.Write(append(data, '\n'))
	return err
}

// Decode implements the two HTTP callers' single first-value decode, retaining
// their reader limits and leaving trailing values unread. ReadValue validates
// before mutating the destination, as V1's Decoder does.
func Decode(reader io.Reader, value any) error {
	input := &recordingReader{reader: reader}
	data, err := jsontext.NewDecoder(input, jsonv1.DefaultOptionsV1()).ReadValue()
	if err == nil {
		return Unmarshal(data, value)
	}
	if err == io.EOF {
		return io.EOF
	}
	var readErr *readerError
	if errors.As(err, &readErr) {
		// V1 returns original reader errors, even wrapped EOF; only its historical
		// exact unexpected-input message is normalized to io.ErrUnexpectedEOF.
		if readErr.err.Error() == "unexpected end of JSON input" {
			return io.ErrUnexpectedEOF
		}
		return readErr.err
	}
	// Revalidate the captured prefix through native V1 unmarshal to retain the
	// concrete standard SyntaxError and offset without duplicating a JSON parser.
	var discarded any
	if syntaxErr := Unmarshal(input.data, &discarded); syntaxErr != nil {
		if syntaxErr.Error() == "unexpected end of JSON input" {
			return io.ErrUnexpectedEOF
		}
		return syntaxErr
	}
	return err
}

type readerError struct{ err error }

func (e *readerError) Error() string { return e.err.Error() }
func (e *readerError) Unwrap() error { return e.err }

type recordingReader struct {
	reader io.Reader
	data   []byte
}

func (r *recordingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.data = append(r.data, p[:n]...)
	if err != nil && err != io.EOF {
		err = &readerError{err: err}
	}
	return n, err
}
