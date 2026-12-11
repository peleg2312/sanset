package api

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// ticketView is Settings > Tickets: the title and body templates of "Copy
// as ticket" (docs/tickets.md), the built-in ones and the placeholders.
type ticketView struct {
	config.Ticket
	DefaultTitle    string   `json:"default_title"`
	DefaultTemplate string   `json:"default_template"`
	Placeholders    []string `json:"placeholders"`
}

func ticketViewOf(t config.Ticket) ticketView {
	return ticketView{Ticket: t, DefaultTitle: defaultTicketTitle, DefaultTemplate: defaultTicketBody, Placeholders: TicketPlaceholders}
}

// setTicketSection saves the ticket templates and base URL. A template the
// same as the built-in one is saved empty, so a later release's wording applies.
func setTicketSection(ov *config.Overlay, v json.RawMessage, reset bool, before *config.Config) (string, error) {
	if reset {
		if ov.Ticket == nil {
			return "", nil
		}
		ov.Ticket = nil
		return "Ticket templates back to config.yaml", nil
	}
	var in config.Ticket
	d := json.NewDecoder(strings.NewReader(string(v)))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("ticket: %w", err)
	}
	in.Title, in.BaseURL = strings.TrimSpace(in.Title), strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	in.Template = strings.TrimSpace(strings.ReplaceAll(in.Template, "\r\n", "\n"))
	if in.Title == defaultTicketTitle {
		in.Title = ""
	}
	if in.Template == defaultTicketBody {
		in.Template = ""
	}
	if err := in.Validate(); err != nil {
		return "", err
	}
	if in == before.API.Ticket {
		return "", nil
	}
	ov.Ticket = &in
	var what []string
	if in.Title != before.API.Ticket.Title {
		what = append(what, "title")
	}
	if in.Template != before.API.Ticket.Template {
		what = append(what, "body")
	}
	if in.BaseURL != before.API.Ticket.BaseURL {
		what = append(what, "base URL "+firstNonEmpty(in.BaseURL, "(browser's address)"))
	}
	return "Ticket template: " + strings.Join(what, ", "), nil
}
