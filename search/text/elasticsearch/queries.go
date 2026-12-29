package elasticsearch

import "encoding/json"

type multiMatchQuery struct {
	Query  string   `json:"query"`
	Type   string   `json:"type"`
	Fields []string `json:"fields"`
}

// boolQuery scores by Must and restricts by Filter.
type boolQuery struct {
	Must   queryContainer `json:"must"`
	Filter map[string]any `json:"filter"`
}

// queryContainer holds exactly one of its fields.
type queryContainer struct {
	MultiMatch *multiMatchQuery `json:"multi_match,omitempty"`
	Bool       *boolQuery       `json:"bool,omitempty"`
}

type searchQuery struct {
	Query queryContainer `json:"query"`
	From  int            `json:"from"`
	Size  int            `json:"size"`
}

type esHit struct {
	ID         string          `json:"_id"`
	Source     json.RawMessage `json:"_source"`
	Highlights json.RawMessage `json:"highlight"`
	Sort       []any           `json:"sort"`
}

type esResponse struct {
	Hits struct {
		Hits  []*esHit
		Total struct{ Value int }
	}
}
