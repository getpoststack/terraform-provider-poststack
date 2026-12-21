package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeAPI is an in-memory PostStack API that answers with the exact
// response shapes of the public OpenAPI document: domains and webhooks
// wrapped in an envelope, camelCase fields, the signing secret beside the
// webhook, API keys flat. Version 0.1.0 of the provider was written
// against a guess of these shapes and could not create a domain or a
// webhook; these tests pin the real ones.
//
// It also behaves like the API in the ways that trip a provider: names are
// lowercased, webhook events come back in a different order, PATCH
// /domains omits dnsRecords, and there is no PATCH /api-keys.
type fakeAPI struct {
	t      *testing.T
	mu     sync.Mutex
	nextID int64

	domains  map[int64]map[string]interface{}
	webhooks map[int64]map[string]interface{}
	apiKeys  map[int64]map[string]interface{}

	// domainPatches records every PATCH /domains body, to assert that an
	// omitted tracking flag is not sent as false.
	domainPatches []map[string]interface{}
	// webhookPatches records every PATCH /webhooks body.
	webhookPatches []map[string]interface{}
	// apiKeyCreates records every POST /api-keys body.
	apiKeyCreates []map[string]interface{}
}

const fakeAPIKey = "sk_test_fake"

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{
		t:        t,
		nextID:   100,
		domains:  map[int64]map[string]interface{}{},
		webhooks: map[int64]map[string]interface{}{},
		apiKeys:  map[int64]map[string]interface{}{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) id() int64 {
	f.nextID++
	return f.nextID
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter, what string) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": what + " not found", "code": "not_found"})
}

func copyMap(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+fakeAPIKey {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized", "code": "unauthorized"})
		return
	}
	if !strings.HasPrefix(r.Header.Get("User-Agent"), "terraform-provider-poststack/") {
		f.t.Errorf("unexpected User-Agent %q", r.Header.Get("User-Agent"))
	}

	var body map[string]interface{}
	if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPatch) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON", "code": "invalid_request"})
			return
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch parts[0] {
	case "domains":
		f.serveDomains(w, r, parts, body)
	case "webhooks":
		f.serveWebhooks(w, r, parts, body)
	case "api-keys":
		f.serveAPIKeys(w, r, parts, body)
	default:
		notFound(w, "route")
	}
}

func (f *fakeAPI) findDomain(ref string) (int64, map[string]interface{}) {
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		return id, f.domains[id]
	}
	for id, d := range f.domains {
		if d["publicId"] == ref {
			return id, d
		}
	}
	return 0, nil
}

func (f *fakeAPI) serveDomains(w http.ResponseWriter, r *http.Request, parts []string, body map[string]interface{}) {
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		name := strings.ToLower(body["name"].(string))
		for _, d := range f.domains {
			if d["name"] == name {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "Domain already registered", "code": "conflict"})
				return
			}
		}
		id := f.id()
		d := map[string]interface{}{
			"id":            id,
			"publicId":      fmt.Sprintf("dom_fake%d", id),
			"name":          name,
			"region":        "eu-central",
			"status":        "pending",
			"openTracking":  body["open_tracking"] == true,
			"clickTracking": body["click_tracking"] == true,
			"createdAt":     "2026-12-21T12:00:00.000Z",
			"dnsRecords": []map[string]interface{}{
				{"id": 1, "domainId": id, "recordType": "TXT", "name": name, "value": "v=spf1 include:spf.poststack.dev ~all", "purpose": "spf", "verified": false},
				{"id": 2, "domainId": id, "recordType": "TXT", "name": "ps1._domainkey." + name, "value": "v=DKIM1; k=rsa; p=MIIB", "purpose": "dkim", "verified": false},
				{"id": 3, "domainId": id, "recordType": "TXT", "name": "_dmarc." + name, "value": "v=DMARC1; p=none", "purpose": "dmarc", "verified": false},
			},
		}
		f.domains[id] = d
		writeJSON(w, http.StatusCreated, map[string]interface{}{"domain": d})
	case len(parts) == 2:
		id, d := f.findDomain(parts[1])
		if d == nil {
			notFound(w, "Domain")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]interface{}{"domain": d})
		case http.MethodPatch:
			f.domainPatches = append(f.domainPatches, body)
			if v, ok := body["open_tracking"].(bool); ok {
				d["openTracking"] = v
			}
			if v, ok := body["click_tracking"].(bool); ok {
				d["clickTracking"] = v
			}
			// Like the real PATCH: the domain without dnsRecords.
			out := copyMap(d)
			delete(out, "dnsRecords")
			writeJSON(w, http.StatusOK, map[string]interface{}{"domain": out})
		case http.MethodDelete:
			delete(f.domains, id)
			writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed", "code": "method_not_allowed"})
		}
	default:
		notFound(w, "route")
	}
}

func toStrings(v interface{}) []string {
	raw, _ := v.([]interface{})
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		out = append(out, e.(string))
	}
	return out
}

func (f *fakeAPI) serveWebhooks(w http.ResponseWriter, r *http.Request, parts []string, body map[string]interface{}) {
	// The API returns events in its own order: here, reverse-sorted.
	normalize := func(events []string) []string {
		sort.Sort(sort.Reverse(sort.StringSlice(events)))
		return events
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		id := f.id()
		wh := map[string]interface{}{
			"id":                  id,
			"url":                 body["url"],
			"events":              normalize(toStrings(body["events"])),
			"active":              true,
			"consecutiveFailures": 0,
			"createdAt":           "2026-12-21T12:00:00.000Z",
		}
		f.webhooks[id] = wh
		writeJSON(w, http.StatusCreated, map[string]interface{}{"webhook": wh, "signingSecret": fmt.Sprintf("whsec_fake%d", id)})
	case len(parts) == 2:
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		wh := f.webhooks[id]
		if wh == nil {
			notFound(w, "Webhook")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]interface{}{"webhook": wh})
		case http.MethodPatch:
			f.webhookPatches = append(f.webhookPatches, body)
			if v, ok := body["url"].(string); ok {
				wh["url"] = v
			}
			if _, ok := body["events"]; ok {
				wh["events"] = normalize(toStrings(body["events"]))
			}
			if v, ok := body["enabled"].(bool); ok {
				wh["active"] = v
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{"webhook": wh})
		case http.MethodDelete:
			delete(f.webhooks, id)
			writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed", "code": "method_not_allowed"})
		}
	default:
		notFound(w, "route")
	}
}

func (f *fakeAPI) serveAPIKeys(w http.ResponseWriter, r *http.Request, parts []string, body map[string]interface{}) {
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		f.apiKeyCreates = append(f.apiKeyCreates, body)
		if body["permission"] == "full_access" && body["allow_full_access"] != true {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Creating a full_access key via API requires allow_full_access: true", "code": "forbidden"})
			return
		}
		mode, _ := body["mode"].(string)
		if mode == "" {
			mode = "live"
		}
		id := f.id()
		key := fmt.Sprintf("sk_%s_fakesecret%d", mode, id)
		k := map[string]interface{}{
			"id":         id,
			"name":       body["name"],
			"permission": body["permission"],
			"mode":       mode,
			"keyPrefix":  key[:12],
			"domainId":   nil,
			"lastUsedAt": nil,
			"createdAt":  "2026-12-21T12:00:00.000Z",
		}
		f.apiKeys[id] = k
		created := copyMap(k)
		created["key"] = key
		writeJSON(w, http.StatusCreated, created)
	case len(parts) == 2:
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		k := f.apiKeys[id]
		if k == nil {
			notFound(w, "API key")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, k)
		case http.MethodDelete:
			delete(f.apiKeys, id)
			writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		default:
			// The real API has no PATCH /api-keys/{id}.
			notFound(w, "route")
		}
	default:
		notFound(w, "route")
	}
}
