package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// Keep CLI JSON stable and keep internal profile hashes out of native results.
type nativeOutput struct {
	io.Writer
	lang string
}

func (n nativeOutput) label(en, ru string) string {
	if n.lang == "ru" {
		return ru
	}
	return en
}
func operationResult(out io.Writer, value any) error {
	n, ok := out.(nativeOutput)
	if !ok {
		return json.NewEncoder(out).Encode(value)
	}
	var b strings.Builder
	tr := n.label
	when := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05 MST") }
	rule := func(r receiveRule) {
		kind := tr("File", "Файл")
		if r.Kind == "image" {
			kind = tr("Image", "Картинка")
		}
		fmt.Fprintf(&b, "%s · %s · ≤ %d %s\n%s %d · %s %s\nID %s\n\n", cleanLabel(r.Peer), kind, r.MaxBytes, tr("bytes", "байт"), tr("Remaining", "Осталось"), r.Remaining, tr("Until", "До"), when(r.Expires), r.ID)
	}
	switch v := value.(type) {
	case receiveRule:
		rule(v)
	case ruleSet:
		if len(v) == 0 {
			b.WriteString(tr("No receive rules.", "Нет правил приёма."))
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			rule(v[k])
		}
	case *outbox:
		fmt.Fprintf(&b, "%s %d · %s %d\n", tr("Groups", "Групп"), len(v.Groups), tr("Jobs", "Заданий"), len(v.Items))
		for _, key := range slices.Sorted(maps.Keys(v.Groups)) {
			var members []string
			for _, p := range v.Groups[key] {
				members = append(members, cleanLabel(p.ID))
			}
			fmt.Fprintf(&b, "@%s · %s\n", cleanLabel(key), strings.Join(members, ", "))
		}
		statuses := map[string]string{"pending": "В очереди", "uncertain": "Доставка не подтверждена", "rejected": "Отклонено", "untrusted": "Нет доверия", "source": "Проверьте источник", "failed": "Ошибка"}
		for _, j := range v.Items {
			state := cleanLabel(j.State)
			if n.lang == "ru" && statuses[state] != "" {
				state = statuses[state]
			}
			fmt.Fprintf(&b, "\n%s · %s · %s\n%s\n%s %d · ID %s\n", state, when(j.Due), cleanLabel(j.Recipient.ID), cleanLabel(j.Path), tr("Attempts", "Попыток"), j.Attempts, j.ID)
		}
	case syncVersion:
		fmt.Fprintf(&b, "%s · %s · %s\nID %s\n", when(v.Created), cleanLabel(v.Kind), cleanLabel(v.Name), v.ID)
	case uiMsg:
		switch v["type"] {
		case "synced":
			fmt.Fprintf(&b, "%s %v · ↑ %v B · ↓ %v B\n", tr("Files", "Файлов"), v["files"], v["sent"], v["received"])
			names, _ := v["conflicts"].([]string)
			for _, name := range names {
				fmt.Fprintf(&b, "%s · %s\n", tr("Conflict", "Конфликт"), cleanLabel(name))
			}
		case "preview", "delivered", "unchanged":
			title := tr("Preview", "Предпросмотр")
			if v["type"] == "delivered" {
				title = tr("Delivered", "Доставлено")
			} else if v["type"] == "unchanged" {
				title = tr("No changes", "Нет изменений")
			}
			fmt.Fprintf(&b, "%s · %v · %v B\n", title, v["entries"], v["bytes"])
			names, _ := v["paths"].([]string)
			for _, name := range names {
				fmt.Fprintln(&b, cleanLabel(name))
			}
		default:
			return errUsage
		}
	default:
		return errUsage
	}
	_, err := io.WriteString(out, b.String())
	return err
}
