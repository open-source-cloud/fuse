package cloudflare

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

const turnstileBase = "https://challenges.cloudflare.com/turnstile/v0"

// ErrOnePurge is returned when purge is not told exactly one thing to clear
var ErrOnePurge = errors.New("set exactly one of urls, tags, hosts, prefixes or everything")

func dnsOperations() []operation {
	const records = "/zones/{zoneId}/dns_records"
	zone, record := pathParam("zoneId", "Id of the zone (the domain)"), pathParam("recordId", "Id of the record, from list")
	fields := func(required bool) []param {
		params := []param{
			bodyParam("type", typeString, "type", "Record type, such as A, CNAME, TXT or MX"),
			bodyParam("name", typeString, "name", "Full name, such as www.example.com"),
			bodyParam("content", typeString, "content", "Value of the record"),
			bodyParam("ttl", typeInt, "ttl", "Seconds to cache the record. 1 lets Cloudflare choose (default)"),
			bodyParam("proxied", typeBool, "proxied", "Send the traffic through Cloudflare (default false)"),
			bodyParam("priority", typeInt, "priority", "Priority, for MX records"),
			bodyParam("comment", typeString, "comment", "Note kept with the record"),
		}
		for i := range params[:3] { // type, name and content
			params[i].Required = required
		}
		return params
	}
	described := []output{
		out("recordId", typeString, "result.id", "Id of the record"),
		out("record", typeMap, "result", "The record, as Cloudflare describes it"),
	}
	return []operation{
		{
			id: "list", method: http.MethodGet, path: records,
			params: []param{
				zone,
				queryParam("name", typeString, "name.exact", "Only this full name"),
				queryParam("type", typeString, "type", "Only this type"),
				queryParam("content", typeString, "content.exact", "Only this value"),
				queryParam("page", typeInt, "page", "Page number (default 1)"),
				queryParam("limit", typeInt, "per_page", "Records per page (default 100)"),
			},
			outputs: []output{
				out("records", typeList, "result", "Records: id, type, name, content, ttl, proxied"),
				out("count", typeInt, "result_info.count", "Records in this page"),
				out("total", typeInt, "result_info.total_count", "Records that match"),
			},
		},
		{id: "create", method: http.MethodPost, path: records, params: append([]param{zone}, fields(true)...), outputs: described},
		{id: "update", method: http.MethodPatch, path: records + "/{recordId}", params: append([]param{zone, record}, fields(false)...), outputs: described},
		{id: "delete", method: http.MethodDelete, path: records + "/{recordId}", params: []param{zone, record}},
	}
}

func cacheOperations() []operation {
	return []operation{{
		id: "purge", method: http.MethodPost, path: "/zones/{zoneId}/purge_cache",
		params: []param{
			pathParam("zoneId", "Id of the zone (the domain)"),
			bodyParam("urls", typeStrings, "files", "Addresses to clear"),
			bodyParam("tags", typeStrings, "tags", "Cache tags to clear"),
			bodyParam("hosts", typeStrings, "hosts", "Host names to clear"),
			bodyParam("prefixes", typeStrings, "prefixes", "Address prefixes to clear, such as www.example.com/blog"),
			bodyParam("everything", typeBool, "purge_everything", "Clear the whole zone"),
		},
		payload: func(c *call) (payload, error) {
			fields, err := c.bodyFields()
			if err != nil {
				return payload{}, err
			}
			if fields["purge_everything"] == false {
				delete(fields, "purge_everything")
			}
			if len(fields) != 1 {
				return payload{}, ErrOnePurge
			}
			return jsonPayload(fields)
		},
	}}
}

func turnstileOperations() []operation {
	return []operation{{
		id: "verify", method: http.MethodPost, path: "/siteverify", noToken: true,
		base: func(*call) (string, error) { return turnstileBase, nil },
		params: []param{
			bodyParam("secretKey", typeString, "secret", "Secret key of the widget. Map it from a credential").needed(),
			bodyParam("token", typeString, "response", "Token the form sent in cf-turnstile-response").needed(),
			bodyParam("remoteIp", typeString, "remoteip", "Address of the visitor"),
			bodyParam("idempotencyKey", typeString, "idempotency_key", "UUID that lets the same token be checked again after a failure"),
		},
		outputs: []output{
			out("valid", typeBool, "success", "True when the visitor passed"),
			out("errors", typeStrings, "error-codes", "Why the token was refused"),
			out("hostname", typeString, "hostname", "Site where the visitor solved it"),
			out("action", typeString, "action", "Action the widget was given"),
			out("solvedAt", typeString, "challenge_ts", "When it was solved"),
		},
		result: turnstileResult,
	}}
}

// turnstileResult reads "success": false as an answer, not as a failed call, unless the secret or
// the service is what failed. Those must not look like a bad visitor.
func turnstileResult(c *call, r *response) (map[string]any, error) {
	var answer map[string]any
	if err := json.Unmarshal(r.body, &answer); err != nil {
		return nil, fmt.Errorf("turnstile: the response (HTTP %d) is not JSON", r.status)
	}
	codes, _ := answer["error-codes"].([]any)
	for _, code := range codes {
		switch code {
		case "missing-input-secret", "invalid-input-secret", "bad-request", "internal-error":
			return nil, fmt.Errorf("turnstile: %v", code)
		}
	}
	return c.outputsFrom(answer), nil
}

func urlScannerOperations() []operation {
	const scanner = "/accounts/{accountId}/urlscanner/v2"
	scan := pathParam("scanId", "Id of the scan")
	return []operation{
		{
			id: "scan", method: http.MethodPost, path: scanner + "/scan",
			params: []param{
				bodyParam("url", typeString, "url", "Address to scan").needed(),
				bodyParam("visibility", typeString, "visibility", "Unlisted, or Public to show the scan in Cloudflare's public listings (default Unlisted)").oneOf("Unlisted", "Public"),
				bodyParam("country", typeString, "country", "Country to scan from, as two letters"),
			},
			payload: func(c *call) (payload, error) {
				fields, err := c.bodyFields()
				if err != nil {
					return payload{}, err
				}
				// Cloudflare's own default is Public, which would publish the address.
				if fields["visibility"] == nil {
					fields["visibility"] = "Unlisted"
				}
				return jsonPayload(fields)
			},
			outputs: []output{
				out("scanId", typeString, "uuid", "Id of the scan. It takes some seconds to finish"),
				out("page", typeString, "result", "Page with the report"),
			},
		},
		{
			id: "result", method: http.MethodGet, path: scanner + "/result/{scanId}", params: []param{scan},
			outputs: []output{
				out("ready", typeBool, "", "False while the scan is running, and for an id that does not exist"),
				out("malicious", typeBool, "verdicts.overall.malicious", "True when Cloudflare found the page malicious"),
				out("verdicts", typeMap, "verdicts", "Verdicts, with categories and tags"),
				out("page", typeMap, "page", "The page: url, domain, country, ip, status"),
				out("lists", typeMap, "lists", "Addresses, domains, IPs and hashes the page used"),
				out("stats", typeMap, "stats", "Counts of requests and data"),
			},
			limit: func(*call) int64 { return 4 * maxJSON },
			result: func(c *call, r *response) (map[string]any, error) {
				answer, err := r.decode()
				if err != nil {
					return nil, err
				}
				result := c.outputsFrom(answer)
				result["ready"] = true
				return result, nil
			},
			recover: func(err *APIError) (map[string]any, error) {
				if err.Status == http.StatusNotFound {
					return map[string]any{"ready": false}, nil
				}
				return nil, err
			},
		},
		{
			id: "screenshot", method: http.MethodGet, path: scanner + "/screenshots/{scanId}.png", binary: true,
			params: []param{scan, queryParam("resolution", typeString, "resolution", "desktop, mobile or tablet (default desktop)").oneOf("desktop", "mobile", "tablet")},
		},
		{
			id: "search", method: http.MethodGet, path: scanner + "/search",
			params: []param{
				queryParam("query", typeString, "q", "Search, such as page.domain:example.com").needed(),
				queryParam("limit", typeInt, "size", "Maximum scans to return"),
			},
			outputs: []output{out("scans", typeList, "results", "Scans: _id, page, task, stats, verdicts")},
		},
	}
}
