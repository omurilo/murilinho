package works

import (
	"fmt"
	"strings"
)

// Title is the name of a specialist as people read it.
func Title(name string) string {
	r := []rune(name)
	if len(r) == 0 {
		return ""
	}
	return strings.ToUpper(string(r[:1])) + string(r[1:])
}

// Line says in one sentence where a work stands.
func Line(w *Work) string {
	out := Title(w.Name) + " · "
	p := w.Active()
	switch {
	case w.Status == Done:
		return out + "trabalho concluído"
	case w.Status == Stopped:
		return out + "trabalho encerrado"
	case p == nil:
		return out + "sem fase"
	}
	out += fmt.Sprintf("%d de %d, %s", p.Pos, len(w.Phases), strings.ToLower(p.Title))
	switch w.Status {
	case WaitsOwner:
		out += " · esperando você"
	case WaitsOther:
		out += " · esperando outra pessoa"
	}
	return out
}

// Tasks turns the phases into the steps of the progress card.
func Tasks(w *Work, now string) []Event {
	var out []Event
	for _, p := range w.Phases {
		status := map[string]string{"pending": "pending", "active": "in_progress", "done": "complete", "skipped": "complete"}[p.State]
		title := p.Title
		switch {
		case p.State == "skipped":
			title += " · pulada"
		case p.State == "active" && now != "":
			title += " · " + now
		}
		out = append(out, Event{"task_id": fmt.Sprintf("phase_%d", p.Pos), "title": title, "status": status})
	}
	return out
}
