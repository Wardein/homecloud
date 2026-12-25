package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"

	"homecloud/internal/notes"
)

type noteInfo struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Changed string `json:"changed" jsonschema:"letzte Änderung in Ortszeit"`
	Pinned  bool   `json:"pinned,omitempty"`
}

type note struct {
	noteInfo
	Text string `json:"text" jsonschema:"Markdown"`
}

func infoOf(n notes.Note) noteInfo {
	return noteInfo{ID: n.ID, Title: n.Title, Changed: n.Updated.Format(minuteFormat), Pinned: n.Pinned}
}

type listNotesIn struct {
	Query string `json:"query,omitempty" jsonschema:"gesuchter Text, Groß- und Kleinschreibung egal"`
}

type listNotesOut struct {
	Notes     []noteInfo `json:"notes"`
	Truncated bool       `json:"truncated,omitempty" jsonschema:"es gibt mehr Notizen, bitte mit query suchen"`
}

func (t *tools) listNotes(ctx context.Context, in listNotesIn) (listNotesOut, error) {
	out := listNotesOut{Notes: []noteInfo{}}
	list, err := t.Notes.List(ctx, t.user)
	if err != nil {
		return out, err
	}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	list = slices.DeleteFunc(list, func(n notes.Note) bool {
		return !strings.Contains(strings.ToLower(n.Title+"\n"+n.Body), query)
	})
	if len(list) > maxResults {
		list, out.Truncated = list[:maxResults], true
	}
	for _, n := range list {
		out.Notes = append(out.Notes, infoOf(n))
	}
	return out, nil
}

func (t *tools) getNote(ctx context.Context, in idIn) (note, error) {
	n, err := t.Notes.Get(ctx, t.user, in.ID)
	if err != nil {
		return note{}, err
	}
	return note{infoOf(n), n.Body}, nil
}

type createNoteIn struct {
	Title string `json:"title,omitempty" jsonschema:"ohne Angabe die erste Zeile des Textes"`
	Text  string `json:"text" jsonschema:"Markdown"`
}

func (t *tools) createNote(ctx context.Context, in createNoteIn) (noteInfo, error) {
	n := notes.Note{Title: strings.TrimSpace(in.Title), Body: strings.ReplaceAll(in.Text, "\r\n", "\n")}
	if n.Title == "" {
		n.Title = notes.TitleFromBody(n.Body)
	}
	if n.Title == "" {
		return noteInfo{}, problem("Die Notiz ist leer.")
	}
	if n.IsPostit() {
		n.Title = notes.PostitTitle
	}
	saved, err := t.Notes.Create(ctx, t.user, n, n.IsPostit())
	if errors.Is(err, notes.ErrConflict) {
		return noteInfo{}, problem("Das Postit gibt es schon. Ergänze es mit append_to_note.")
	}
	if err != nil {
		return noteInfo{}, err
	}
	return infoOf(saved), nil
}

type appendIn struct {
	ID   int64  `json:"id"`
	Text string `json:"text" jsonschema:"beginnt in einer neuen Zeile; für einen neuen Absatz eine Leerzeile voranstellen"`
}

func (t *tools) appendToNote(ctx context.Context, in appendIn) (note, error) {
	text := strings.TrimRight(strings.ReplaceAll(in.Text, "\r\n", "\n"), " \n")
	if strings.TrimSpace(text) == "" {
		return note{}, problem("Der Text ist leer.")
	}
	n, err := t.Notes.Get(ctx, t.user, in.ID)
	if err != nil {
		return note{}, err
	}
	body := strings.TrimRight(n.Body, "\n")
	if body != "" {
		body += "\n"
	}
	n, err = t.Notes.Update(ctx, n, n.WithBody(body+text))
	if err != nil {
		return note{}, err
	}
	return note{infoOf(n), n.Body}, nil
}
