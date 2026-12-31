package timeline

import (
	"fmt"
	"strings"

	"github.com/sparrow-agent/sparrow-agent/session"
)

// ReferencePart preserves the second text block of a composed user message.
// The composer validates the format before treating it as metadata.
func ReferencePart(msg *session.Message) string {
	if len(msg.Content) < 2 || msg.Content[0].Type != session.ContentTypeText || msg.Content[1].Type != session.ContentTypeText {
		return ""
	}
	for _, block := range msg.Content[2:] {
		if block.Type != session.ContentTypeImage {
			return ""
		}
	}
	return msg.Content[1].Text
}

// FromTranscript replays a persisted session transcript along res.Path (or
// tr.Entries when res is nil) into a timeline Snapshot.
func FromTranscript(tr *session.Transcript, res *session.BranchResolution) (Snapshot, error) {
	leafID := ""
	if tr != nil {
		leafID = tr.LeafID
	}
	if res != nil && res.LeafID != "" {
		leafID = res.LeafID
	}
	return FromTranscriptAtLeaf(tr, res, leafID, false)
}

// FromTranscriptAtLeaf replays tr at activeLeafID. When explicitRoot is true
// and activeLeafID is empty, it returns an empty message timeline (preserving
// the full navigable tree with no active path).
func FromTranscriptAtLeaf(tr *session.Transcript, res *session.BranchResolution, activeLeafID string, explicitRoot bool) (Snapshot, error) {
	if tr == nil {
		return Snapshot{}, fmt.Errorf("timeline: transcript must not be nil")
	}
	if explicitRoot && activeLeafID == "" {
		return Snapshot{
			LeafID: "",
			Tree:   BuildTreeAtLeaf(tr, "", false),
		}, nil
	}

	source := tr.Header.Cwd
	// A fork copies entries verbatim without a per-call working directory.
	if tr.Header.ParentSession != "" || tr.Header.ContextFrom != "" {
		source = ""
	}
	entries := tr.Entries
	if res != nil {
		entries = res.Path
	}

	var (
		items        []Item
		toolIndex    = make(map[string]int)
		unmatched    = make(map[string]bool) // toolCallID -> assistant stopped aborted/error
		usage        UsageSnapshot
		lastProvider string
		lastAPI      string
	)

	for _, e := range entries {
		switch e.Type {
		case session.EntryTypeMessage:
			if e.Message == nil {
				continue
			}
			msg := e.Message
			switch msg.Role {
			case session.RoleUser:
				var textBuf strings.Builder
				var images []ImageRef
				for _, b := range msg.Content {
					switch b.Type {
					case session.ContentTypeText:
						textBuf.WriteString(b.Text)
					case session.ContentTypeImage:
						images = append(images, ImageRef{
							Data:     b.Data,
							MIMEType: b.MimeType,
						})
					}
				}
				items = append(items, Item{
					ID:            "user:" + e.ID,
					EntryID:       e.ID,
					ParentEntryID: e.ParentID,
					Kind:          ItemUser,
					Timestamp:     e.Timestamp,
					User: &UserItem{
						ReferenceHint: ReferencePart(msg),
						Text:          textBuf.String(),
						Images:        images,
					},
				})

			case session.RoleAssistant:
				stoppedAbnormal := msg.StopReason == "aborted" || msg.StopReason == "error"
				for idx, b := range msg.Content {
					switch b.Type {
					case session.ContentTypeThinking:
						if b.Thinking == "" && !b.Redacted {
							continue
						}
						text := b.Thinking
						if b.Redacted && text == "" {
							text = "[redacted thinking]"
						}
						items = append(items, Item{
							ID:            fmt.Sprintf("thinking:%s:%d", e.ID, idx),
							EntryID:       e.ID,
							ParentEntryID: e.ParentID,
							Kind:          ItemThinking,
							Timestamp:     e.Timestamp,
							Thinking: &ThinkingItem{
								Text:      text,
								Streaming: false,
								StartedAt: e.Timestamp,
								EndedAt:   e.Timestamp,
							},
						})
					case session.ContentTypeText:
						if b.Text == "" {
							continue
						}
						items = append(items, Item{
							ID:            fmt.Sprintf("assistant:%s:%d", e.ID, idx),
							EntryID:       e.ID,
							ParentEntryID: e.ParentID,
							Kind:          ItemAssistant,
							Timestamp:     e.Timestamp,
							Assistant: &AssistantItem{
								Text:      b.Text,
								Streaming: false,
								Provider:  msg.Provider,
								Model:     msg.Model,
							},
						})
					case session.ContentTypeToolCall:
						callID := b.ID
						itemID := "tool:" + callID
						if callID == "" {
							itemID = fmt.Sprintf("tool:%s:%d", e.ID, idx)
						}
						toolIndex[callID] = len(items)
						if callID != "" {
							unmatched[callID] = stoppedAbnormal
						}
						items = append(items, Item{
							ID:            itemID,
							EntryID:       e.ID,
							ParentEntryID: e.ParentID,
							Kind:          ItemToolCall,
							Timestamp:     e.Timestamp,
							ToolCall: &ToolCallItem{
								ToolCallID: callID, History: true, SourceDir: source,
								ToolName:  b.Name,
								Arguments: cloneRaw(b.Arguments),
								Status:    ToolCompleted,
								StartedAt: e.Timestamp,
							},
						})
					}
				}
				if msg.Usage != nil {
					prov := msg.Provider
					if prov != "" {
						lastProvider = prov
					} else {
						prov = lastProvider
					}
					api := msg.API
					if api != "" {
						lastAPI = api
					} else {
						api = lastAPI
					}
					if isAnthropicAccounting(prov, api, msg.Usage.CacheWriteTokens) {
						usage.ContextUsedTokens = msg.Usage.InputTokens + msg.Usage.CacheReadTokens + msg.Usage.CacheWriteTokens + msg.Usage.OutputTokens
					} else {
						usage.ContextUsedTokens = msg.Usage.InputTokens + msg.Usage.OutputTokens
					}
					AccumulateUsage(
						&usage,
						msg.Usage.InputTokens,
						msg.Usage.OutputTokens,
						msg.Usage.CacheReadTokens,
						msg.Usage.CacheWriteTokens,
						msg.Usage.EstimatedCostUSD,
						prov,
						api,
					)
				}

			case session.RoleToolResult:
				output := formatContentBlocks(msg.Content)
				status := ToolCompleted
				if msg.IsError {
					status = ToolError
				}
				if msg.ToolCallID != "" {
					if idx, ok := toolIndex[msg.ToolCallID]; ok {
						tc := items[idx].ToolCall
						tc.FinalOutput = output
						tc.IsError = msg.IsError
						tc.Status = status
						tc.ResultMatched = !msg.IsError && (msg.ToolName == "" || msg.ToolName == tc.ToolName)
						tc.EndedAt = e.Timestamp
						delete(unmatched, msg.ToolCallID)
						continue
					}
				}
				itemID := "tool:" + msg.ToolCallID
				if msg.ToolCallID == "" {
					itemID = "tool:orphan:" + e.ID
				}
				if msg.ToolCallID != "" {
					toolIndex[msg.ToolCallID] = len(items)
				}
				items = append(items, Item{
					ID:            itemID,
					EntryID:       e.ID,
					ParentEntryID: e.ParentID,
					Kind:          ItemToolCall,
					Timestamp:     e.Timestamp,
					ToolCall: &ToolCallItem{
						ToolCallID:  msg.ToolCallID,
						ToolName:    msg.ToolName,
						FinalOutput: output,
						IsError:     msg.IsError,
						Status:      status,
						StartedAt:   e.Timestamp,
						EndedAt:     e.Timestamp,
					},
				})
			}

		case session.EntryTypeCompaction:
			if e.Compaction == nil {
				continue
			}
			body := e.Compaction.Summary
			if e.Compaction.TokensBefore > 0 {
				body = fmt.Sprintf("压缩前 %d tokens", e.Compaction.TokensBefore)
			}
			items = append(items, Item{
				ID:            "notice:" + e.ID,
				EntryID:       e.ID,
				ParentEntryID: e.ParentID,
				Kind:          ItemNotice,
				Timestamp:     e.Timestamp,
				Notice: &NoticeItem{
					Level: NoticeInfo,
					Kind:  NoticeCompaction,
					Title: "历史上下文已压缩",
					Body:  body,
				},
			})

		case session.EntryTypeBranchSummary:
			if e.BranchSummary == nil {
				continue
			}
			items = append(items, Item{
				ID:            "notice:" + e.ID,
				EntryID:       e.ID,
				ParentEntryID: e.ParentID,
				Kind:          ItemNotice,
				Timestamp:     e.Timestamp,
				Notice: &NoticeItem{
					Level:       NoticeInfo,
					Kind:        NoticeBranchSummary,
					Title:       "分支切换摘要",
					Body:        e.BranchSummary.Summary,
					FromEntryID: e.BranchSummary.FromID,
				},
			})

		case session.EntryTypeUsage:
			if e.Usage == nil {
				continue
			}
			prov := e.Usage.Provider
			if prov != "" {
				lastProvider = prov
			} else {
				prov = lastProvider
			}
			AccumulateUsage(
				&usage,
				e.Usage.InputTokens,
				e.Usage.OutputTokens,
				e.Usage.CacheReadTokens,
				e.Usage.CacheWriteTokens,
				e.Usage.EstimatedCostUSD,
				prov,
				"",
			)
		}
	}

	for callID, stoppedAbnormal := range unmatched {
		if !stoppedAbnormal {
			continue
		}
		if idx, ok := toolIndex[callID]; ok && items[idx].ToolCall != nil {
			items[idx].ToolCall.Status = ToolError
			items[idx].ToolCall.IsError = true
			if items[idx].ToolCall.FinalOutput == "" {
				items[idx].ToolCall.FinalOutput = "无返回结果"
			}
		}
	}

	ComputeUsageRatios(&usage, lastProvider, lastAPI)
	leafID := activeLeafID
	if !explicitRoot {
		if leafID == "" {
			leafID = tr.LeafID
		}
		if res != nil && res.LeafID != "" {
			leafID = res.LeafID
		}
	}
	return Snapshot{
		Items:  items,
		Usage:  usage,
		LeafID: leafID,
		Tree:   BuildTreeAtLeaf(tr, leafID, !explicitRoot),
	}, nil
}

func formatContentBlocks(blocks []session.ContentBlock) string {
	var b strings.Builder
	for _, block := range blocks {
		switch block.Type {
		case session.ContentTypeText:
			b.WriteString(block.Text)
		case session.ContentTypeImage:
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			mime := block.MimeType
			if mime == "" {
				mime = "image/*"
			}
			fmt.Fprintf(&b, "[image: %s]", mime)
		}
	}
	return b.String()
}
