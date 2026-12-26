// Package filtertest is the one table of filters, over one set of documents, that
// every search backend's tests run. It is what holds the backends to the same
// reading of a filter.
package filtertest

import (
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
)

// Query is a word in every document's Body, for the backends that search by text.
const Query = "report"

// Injection is a value that escapes a carelessly quoted string. Exactly one
// document has it as its owner.
const Injection = `x' OR '1'='1`

type (
	// Document is what the table's filters are run over.
	Document struct {
		Count    *int     `json:"count,omitempty"`
		Active   *bool    `json:"active,omitempty"`
		ID       string   `json:"id"`
		TenantID string   `json:"tenant_id"`
		Owner    string   `json:"owner,omitempty"`
		Body     string   `json:"body"`
		Tags     []string `json:"tags,omitempty"`
		Score    float64  `json:"score"`
	}

	// Case is one filter and the IDs of the documents it matches.
	Case struct {
		Filter  searchfilter.Filter
		Name    string
		WantIDs []string
		// MixesTypes marks an Or of a string and a number, which Algolia refuses.
		MixesTypes bool
	}
)

// Documents returns the documents the table is written against. The IDs are
// numeric because Qdrant accepts nothing freer.
func Documents() []*Document {
	return []*Document{
		{ID: "1", TenantID: "a", Owner: "ann", Body: "report one", Count: new(1), Active: new(true), Score: 1.5, Tags: []string{"red", "blue"}},
		{ID: "2", TenantID: "a", Owner: "bob", Body: "report two", Count: new(2), Active: new(false), Score: 2.5, Tags: []string{"red"}},
		{ID: "3", TenantID: "a", Owner: `quo"te`, Body: "report three", Count: new(3), Active: new(true), Score: 3.5},
		// No owner, count, active or tags, which is what Not has to agree about.
		{ID: "4", TenantID: "a", Body: "report four", Score: 4.5},
		{ID: "5", TenantID: "b", Owner: "ann", Body: "report five", Count: new(1), Active: new(true), Score: 1.5, Tags: []string{"blue"}},
		{ID: "6", TenantID: "b", Owner: Injection, Body: "report six", Count: new(-2), Active: new(false), Score: 2.5},
		// Shares a word with tenant a, which an analyzed comparison would match.
		{ID: "7", TenantID: "a b", Owner: "ann bob", Body: "report seven", Score: 7.5},
	}
}

// Cases returns the table.
func Cases() []*Case {
	eq, in, and, or, not := searchfilter.Eq, searchfilter.In, searchfilter.And, searchfilter.Or, searchfilter.Not

	return []*Case{
		{Name: "no filter", WantIDs: []string{"1", "2", "3", "4", "5", "6", "7"}},
		{Name: "eq string", Filter: eq("tenant_id", "a"), WantIDs: []string{"1", "2", "3", "4"}},
		{Name: "eq string with a space", Filter: eq("tenant_id", "a b"), WantIDs: []string{"7"}},
		{Name: "eq the document ID", Filter: eq("id", "3"), WantIDs: []string{"3"}},
		{Name: "eq integer", Filter: eq("count", 1), WantIDs: []string{"1", "5"}},
		{Name: "eq negative integer", Filter: eq("count", -2), WantIDs: []string{"6"}},
		{Name: "eq integer spelled as a float", Filter: eq("count", 2.0), WantIDs: []string{"2"}},
		{Name: "eq float", Filter: eq("score", 2.5), WantIDs: []string{"2", "6"}},
		{Name: "eq true", Filter: eq("active", true), WantIDs: []string{"1", "3", "5"}},
		{Name: "eq false", Filter: eq("active", false), WantIDs: []string{"2", "6"}},
		{Name: "eq any element of an array", Filter: eq("tags", "blue"), WantIDs: []string{"1", "5"}},
		{Name: "eq value nothing has", Filter: eq("tenant_id", "c")},
		{Name: "eq field nothing has", Filter: eq("nonexistent", "a")},
		{Name: "eq value with SQL in it", Filter: eq("owner", Injection), WantIDs: []string{"6"}},
		{Name: "eq value with a double quote", Filter: eq("owner", `quo"te`), WantIDs: []string{"3"}},
		{Name: "in strings", Filter: in("owner", "ann", "bob"), WantIDs: []string{"1", "2", "5"}},
		{Name: "in integers", Filter: in("count", 2, 3), WantIDs: []string{"2", "3"}},
		{Name: "in floats", Filter: in("score", 1.5, 3.5), WantIDs: []string{"1", "3", "5"}},
		{Name: "in booleans", Filter: in("active", true, false), WantIDs: []string{"1", "2", "3", "5", "6"}},
		{Name: "and", Filter: and(eq("tenant_id", "a"), eq("active", true)), WantIDs: []string{"1", "3"}},
		{Name: "and of one", Filter: and(eq("tenant_id", "b")), WantIDs: []string{"5", "6"}},
		{Name: "or", Filter: or(eq("owner", "bob"), eq("tenant_id", "b")), WantIDs: []string{"2", "5", "6"}},
		{Name: "not string", Filter: not(eq("owner", "ann")), WantIDs: []string{"2", "3", "4", "6", "7"}},
		{Name: "not number", Filter: not(eq("count", 1)), WantIDs: []string{"2", "3", "4", "6", "7"}},
		{Name: "not array element", Filter: not(eq("tags", "red")), WantIDs: []string{"3", "4", "5", "6", "7"}},
		{Name: "not in", Filter: not(in("owner", "ann", "bob")), WantIDs: []string{"3", "4", "6", "7"}},
		{Name: "not field nothing has", Filter: not(eq("nonexistent", "a")), WantIDs: []string{"1", "2", "3", "4", "5", "6", "7"}},
		{Name: "not not", Filter: not(not(eq("tenant_id", "b"))), WantIDs: []string{"5", "6"}},
		{Name: "not and", Filter: not(and(eq("tenant_id", "a"), eq("active", true))), WantIDs: []string{"2", "4", "5", "6", "7"}},
		{Name: "not or", Filter: not(or(eq("tenant_id", "a"), eq("active", true))), WantIDs: []string{"6", "7"}},
		{
			Name:    "or inside and",
			Filter:  and(eq("tenant_id", "a"), or(eq("owner", "ann"), eq("tags", "red"))),
			WantIDs: []string{"1", "2"},
		},
		{
			Name:    "and inside or",
			Filter:  or(and(eq("tenant_id", "a"), eq("owner", "ann")), and(eq("tenant_id", "b"), not(eq("tags", "blue")))),
			WantIDs: []string{"1", "6"},
		},
		{Name: "or of a string and a number", MixesTypes: true, Filter: or(eq("tenant_id", "b"), eq("count", 3)), WantIDs: []string{"3", "5", "6"}},
	}
}
