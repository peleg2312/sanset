package unisphere

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// A category answer asked with metric_type=All carries every diagnostic
// metric of the category (over a hundred per storage group). A refill after a
// long outage asks up to 24 h in one answer: 288 rows per storage group.
// Decoded whole, every metric of every row would sit in memory at once
// (gigabytes on a large array). The collector keeps only the fields it stores
// (CategoryKeep), so the answer is decoded as it arrives and every other
// field is skipped (DecodeStream). The probe still reads every field.

// keepDecode is the per-field filter for a category's answer, or nil to keep
// every field: only categories with a CategoryKeep list are filtered (Array,
// RDFS, RDFA and categories added in config are small or read by other
// parsers, and keep all).
func keepDecode(category string) func(string) bool {
	keep, ok := CategoryKeep[category]
	if !ok || len(keep) == 0 {
		return nil
	}
	return func(field string) bool {
		return strings.EqualFold(field, "timestamp") || keepField(category, field)
	}
}

// DecodeStream decodes the answer as the bytes arrive (httpx.StreamDecoder),
// keeping only the row fields m.keep accepts.
func (m *CategoryMetrics) DecodeStream(r io.Reader) error {
	m.ID, m.MetricInstances, m.Message = "", nil, "" // a retried call decodes again into the same value
	dec := json.NewDecoder(r)
	if m.keep == nil {
		type plain CategoryMetrics // no DecodeStream method
		return dec.Decode((*plain)(m))
	}
	if err := wantDelim(dec, '{'); err != nil {
		return err
	}
	var skip json.RawMessage
	for dec.More() {
		key, err := keyToken(dec)
		if err != nil {
			return err
		}
		switch {
		case strings.EqualFold(key, "id"):
			if err := dec.Decode(&m.ID); err != nil {
				return err
			}
		case strings.EqualFold(key, "metric_instances"):
			if err := m.decodeInstances(dec); err != nil {
				return err
			}
		case strings.EqualFold(key, "message"):
			if err := dec.Decode(&skip); err != nil {
				return err
			}
			if json.Unmarshal(skip, &m.Message) != nil {
				m.Message = string(skip)
			}
		default:
			if err := dec.Decode(&skip); err != nil {
				return err
			}
		}
	}
	return wantDelim(dec, '}')
}

func (m *CategoryMetrics) decodeInstances(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil // "metric_instances": null
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return fmt.Errorf("metric_instances: want an array, got %v", tok)
	}
	var skip json.RawMessage
	for dec.More() {
		if err := wantDelim(dec, '{'); err != nil {
			return err
		}
		var inst metricInstance
		for dec.More() {
			key, err := keyToken(dec)
			if err != nil {
				return err
			}
			switch {
			case strings.EqualFold(key, "id"):
				if err := dec.Decode(&skip); err != nil {
					return err
				}
				inst.ID = flexID(skip) // text or a number (perf3.go)
			case strings.EqualFold(key, "metrics"):
				rows, err := m.decodeRows(dec)
				if err != nil {
					return err
				}
				inst.Metrics = rows
			default:
				if err := dec.Decode(&skip); err != nil {
					return err
				}
			}
		}
		if err := wantDelim(dec, '}'); err != nil {
			return err
		}
		m.MetricInstances = append(m.MetricInstances, inst)
	}
	return wantDelim(dec, ']')
}

func (m *CategoryMetrics) decodeRows(dec *json.Decoder) ([]map[string]json.RawMessage, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, fmt.Errorf("metrics: want an array, got %v", tok)
	}
	var rows []map[string]json.RawMessage
	var skip json.RawMessage
	for dec.More() {
		if err := wantDelim(dec, '{'); err != nil {
			return nil, err
		}
		row := map[string]json.RawMessage{}
		for dec.More() {
			key, err := keyToken(dec)
			if err != nil {
				return nil, err
			}
			if !m.keep(key) {
				if err := dec.Decode(&skip); err != nil {
					return nil, err
				}
				continue
			}
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return nil, err
			}
			row[key] = v
		}
		if err := wantDelim(dec, '}'); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, wantDelim(dec, ']')
}

func wantDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return fmt.Errorf("unexpected %v, want %v", tok, want)
	}
	return nil
}

func keyToken(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	k, ok := tok.(string)
	if !ok {
		return "", fmt.Errorf("unexpected %v, want an object key", tok)
	}
	return k, nil
}
