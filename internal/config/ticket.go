package config

import (
	"fmt"
	"net/url"
	"strings"
)

// Ticket is api.ticket: how "Copy as ticket" words a ticket (docs/tickets.md).
// SANset never calls a ticket system: people paste or upload what it makes.
type Ticket struct {
	// Title and Template use {placeholders} (docs/tickets.md lists them);
	// empty: SANset's own.
	Title    string `yaml:"title,omitempty" json:"title"`
	Template string `yaml:"template,omitempty" json:"template"`
	// BaseURL starts the links back to SANset (https://sanset.example.local);
	// empty: the address the browser used.
	BaseURL string `yaml:"base_url,omitempty" json:"base_url"`
}

// Validate checks the base URL and the templates' size.
func (t Ticket) Validate() error {
	if u := strings.TrimSpace(t.BaseURL); u != "" {
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" {
			return fmt.Errorf("api.ticket.base_url: want https://host[:port], got %q", u)
		}
	}
	if len(t.Title) > 300 || len(t.Template) > 8000 {
		return fmt.Errorf("api.ticket: title at most 300 characters, template at most 8,000")
	}
	return nil
}
