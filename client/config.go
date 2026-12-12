package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
)

// Config is the Tenant's configuration store. Values are raw bytes (at most
// 64 KiB); Resolve merges layered configuration documents.
type Config struct{ c *Client }

// Config returns the Tenant's configuration store.
func (c *Client) Config() *Config { return &Config{c: c} }

// ConfigEntry is a stored configuration value.
type ConfigEntry struct {
	Key     string
	Value   []byte
	Version string
}

type configEntryWire struct {
	Version string `json:"version"`
	Value   []byte `json:"value"`
}

func (w configEntryWire) entry(key string) *ConfigEntry {
	e := &ConfigEntry{Key: key, Value: w.Value, Version: w.Version}
	if e.Value == nil {
		e.Value = []byte{}
	}
	return e
}

// Get reads a key. A missing key fails with ErrNotFound. Options: Consistency.
func (g *Config) Get(ctx context.Context, key string, opts ...Option) (*ConfigEntry, error) {
	o, err := g.c.collect(opts, optConsistency)
	if err != nil {
		return nil, err
	}
	r := Request{Method: "GET", Path: "/v1/config/entry", Query: url.Values{"key": {key}}, Consistency: o.consistency}
	return readCall(ctx, g.c, r, func(w configEntryWire) (*ConfigEntry, error) { return w.entry(key), nil })
}

// ConfigItem is one result of GetMany: Entry, or Err.
type ConfigItem struct {
	Key   string
	Entry *ConfigEntry
	Err   error
}

// GetMany reads 1-64 keys in order, duplicates kept. It is not a snapshot.
// Options: Consistency.
func (g *Config) GetMany(ctx context.Context, keys []string, opts ...Option) ([]ConfigItem, error) {
	o, err := g.c.collect(opts, optConsistency)
	if err != nil {
		return nil, err
	}
	r := Request{Method: "POST", Path: "/v1/config/batch", Body: struct {
		Keys []string `json:"keys"`
	}{keys}, Consistency: o.consistency}
	return readCall(ctx, g.c, r, func(w struct {
		Items []struct {
			Key   string           `json:"key"`
			Entry *configEntryWire `json:"entry"`
			Error *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"items"`
	}) ([]ConfigItem, error) {
		items := make([]ConfigItem, len(w.Items))
		for i, item := range w.Items {
			items[i].Key = item.Key
			if item.Error != nil {
				items[i].Err = &Error{Code: canonicalCode(item.Error.Code), Message: item.Error.Message}
			} else if item.Entry != nil {
				items[i].Entry = item.Entry.entry(item.Key)
			}
		}
		return items, nil
	})
}

// ResolvedConfig is the read-only merge of a layered key (one starting with
// '/'). Version fingerprints the inputs; it is not usable with IfVersion.
// Numbers are json.Number to keep their precision.
type ResolvedConfig struct {
	Key     string         `json:"key"`
	Version string         `json:"version"`
	Value   map[string]any `json:"value"`
	Sources []struct {
		Key     string `json:"key"`
		Version string `json:"version"`
		Format  string `json:"format"`
	} `json:"sources"`
}

// Resolve merges the configuration layers of key, which must start with '/'.
// Options: Consistency.
func (g *Config) Resolve(ctx context.Context, key string, opts ...Option) (*ResolvedConfig, error) {
	o, err := g.c.collect(opts, optConsistency)
	if err != nil {
		return nil, err
	}
	if len(key) == 0 || key[0] != '/' {
		return nil, invalid("Resolve needs a key starting with '/'")
	}
	r := Request{Method: "GET", Path: "/v1/config/resolve", Query: url.Values{"key": {key}}, Consistency: o.consistency}
	var raw []byte
	if err := g.c.Do(ctx, r, &raw); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var out ResolvedConfig
	if err := decoder.Decode(&out); err != nil {
		return nil, &Error{Code: CodeUnavailable, Message: "malformed response", Cause: err}
	}
	return &out, nil
}

// Put stores value. Options: IfAbsent, IfVersion, WithRequestID.
func (g *Config) Put(ctx context.Context, key string, value []byte, opts ...Option) (WriteResult, error) {
	o, err := g.c.collect(opts, optIfAbsent|optVersion|optRequestID)
	if err != nil {
		return WriteResult{}, err
	}
	return g.write(ctx, "PUT", key, configMutation{RequestID: o.requestID, Value: value, IfAbsent: o.ifAbsent, Version: o.version})
}

// Delete removes a key. Options: IfVersion, WithRequestID.
func (g *Config) Delete(ctx context.Context, key string, opts ...Option) (WriteResult, error) {
	o, err := g.c.collect(opts, optVersion|optRequestID)
	if err != nil {
		return WriteResult{}, err
	}
	return g.write(ctx, "DELETE", key, configMutation{RequestID: o.requestID, Version: o.version})
}

type configMutation struct {
	RequestID string          `json:"request_id"`
	Value     []byte          `json:"value,omitempty"`
	IfAbsent  bool            `json:"if_absent,omitempty"`
	Version   string          `json:"version,omitempty"`
	Reference json.RawMessage `json:"reference,omitempty"`
}

// write sends a Config mutation. An uncertain regional write answers with a
// reference to its original operation; Resend carries it so the write is
// resumed instead of executed again.
func (g *Config) write(ctx context.Context, method, key string, m configMutation) (WriteResult, error) {
	var send func(context.Context, configMutation) (WriteResult, error)
	send = func(ctx context.Context, m configMutation) (WriteResult, error) {
		r := Request{Method: method, Path: "/v1/config/entry", Query: url.Values{"key": {key}}, RequestID: m.RequestID, Body: m}
		result, err := writeCall(ctx, g.c, r, same[WriteResult])
		var failure *Error
		if errors.As(err, &failure) && failure.Uncertain {
			var body struct {
				Reference json.RawMessage `json:"reference"`
			}
			if json.Unmarshal(failure.body, &body) == nil && len(body.Reference) > 0 && string(body.Reference) != "null" {
				resumed := m
				resumed.Reference = body.Reference
				failure.resend = func(ctx context.Context) (any, error) { return send(ctx, resumed) }
			}
		}
		return result, err
	}
	return send(ctx, m)
}
