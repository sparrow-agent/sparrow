package timeline

import (
	"slices"
	"testing"
	"time"
)

func TestRestoreFollowUps(t *testing.T) {
	r := NewReducer(time.Now)
	r.AppendUserMessage("old", nil, "")
	start := r.Len()
	r.AppendUserMessage("manual", nil, "")
	r.AppendUserMessage("steer", nil, "steer")
	r.AppendUserMessage("next", nil, "follow_up")
	reply := Item{ID: "live", Kind: ItemAssistant, Assistant: &AssistantItem{Text: "answer"}}
	r.appendItem(reply)
	fresh := map[string]bool{}
	var replay []Item
	for _, v := range []string{"manual", "steer", "next", "reminder1", "reminder2"} {
		fresh[v] = true
		replay = append(replay, Item{Kind: ItemUser, ID: "user:" + v, EntryID: v, User: &UserItem{Text: v}})
	}
	reply.EntryID = "confirmed"
	fresh["confirmed"] = true
	replay = append(replay, reply)
	if p := r.RestoreFollowUps(start, replay, fresh); p == nil || p.Op != OpReset {
		t.Fatal("missing reset")
	}
	var got []string
	for _, it := range r.Snapshot().Items {
		if it.User != nil {
			got = append(got, it.User.Text)
		} else {
			got = append(got, it.ID)
		}
	}
	if !slices.Equal(got, []string{"old", "manual", "steer", "next", "reminder1", "reminder2", "live"}) {
		t.Fatal(got)
	}
	if r.RestoreFollowUps(start, replay, fresh) != nil {
		t.Fatal("duplicate")
	}
}

func TestRestoreFollowUpsIdenticalQueuedText(t *testing.T) {
	user := func(id, text string) Item {
		return Item{ID: "user:" + id, Kind: ItemUser, EntryID: id, User: &UserItem{Text: text}}
	}
	answer := func(id string) Item {
		return Item{ID: "answer:" + id, Kind: ItemAssistant, EntryID: id, Assistant: &AssistantItem{Text: id}}
	}
	for _, outcome := range []string{"completed", "failed", "aborted"} {
		t.Run(outcome, func(t *testing.T) {
			r := NewReducer(time.Now)
			r.AppendUserMessage("U", nil, "")
			r.appendItem(answer("A"))
			r.appendItem(answer("B"))
			queued := r.AppendUserMessage("X", nil, "follow_up").Item.ID
			replay := []Item{user("U", "U"), answer("A"), user("R", "X"), answer("B")}
			if outcome == "completed" {
				r.appendItem(answer("C"))
				replay = append(replay, user("M", "X"), answer("C"))
			} else {
				r.AppendNotice(NoticeWarning, NoticeConflict, outcome, "")
			}
			fresh := map[string]bool{}
			for _, it := range replay {
				fresh[it.EntryID] = true
			}
			if r.RestoreFollowUps(0, replay, fresh) == nil {
				t.Fatal("no reconciliation")
			}
			bindings := r.SyncEntryIDs(replay, "", TreeSnapshot{})
			if _, ok := bindings[queued]; ok {
				t.Fatal("ambiguous optimistic row acquired an entry")
			}
			var got, want []string
			for _, it := range r.Snapshot().Items {
				if it.Kind != ItemNotice {
					got = append(got, it.EntryID)
				}
			}
			for _, it := range replay {
				want = append(want, it.EntryID)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("entries %v want %v", got, want)
			}
			if r.RestoreFollowUps(0, replay, fresh) != nil {
				t.Fatal("reconciliation must be idempotent")
			}
		})
	}
}
