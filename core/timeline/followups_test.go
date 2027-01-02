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
