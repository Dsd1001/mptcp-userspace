package multipath

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// DecodeStrictJSON accepts exactly one JSON value and no unknown fields.
func DecodeStrictJSON(data []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("only one JSON value is allowed")
	}
	return nil
}
