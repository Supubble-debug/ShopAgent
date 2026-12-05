package domain

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func memoryFixture(text string, n int) (ConversationRecord, StructuredMemory) {
	r := ConversationRecord{AccountID: "a", SessionID: "s", RunID: fmt.Sprintf("r%d", n), MessageID: fmt.Sprintf("m%d", n), UserQuery: text, FinalAnswer: "用户不要苹果，库存还有10件", CreatedAt: time.Unix(int64(n), 0)}
	m := StructuredMemory{ID: StructuredMemoryID(r, 0), SchemaVersion: 1, Version: int64(n), SourceRunID: r.RunID, SourceMessageID: r.MessageID, OccurredAt: r.CreatedAt, UpdatedAt: time.Now(), Start: 0, End: len([]rune(text)), SourceHash: StructuredSourceHash(r)}
	m.Items = []StructuredMemoryItem{{ID: m.ID + "_0", Kind: "constraint", Speaker: "user", Quote: text, Scope: "m1", Target: "电脑", Key: "预算", Operation: "assert", Relation: "new", Status: "active"}}
	return r, m
}
func TestStructuredMemoryCorrectionReturnAndReintroduction(t *testing.T) {
	r1, a := memoryFixture("电脑预算3000", 1)
	if err := ValidateStructuredMemory(a, r1, nil); err != nil {
		t.Fatal(err)
	}
	r2, b := memoryFixture("电脑预算改4000", 2)
	b.Items[0].Operation = "correct"
	b.Items[0].Relation = "correct"
	b.Items[0].Supersedes = []string{a.Items[0].ID}
	if err := ValidateStructuredMemory(b, r2, []StructuredMemory{a}); err != nil {
		t.Fatal(err)
	}
	r3, c := memoryFixture("电脑预算改回3000", 3)
	c.Items[0].Operation = "correct"
	c.Items[0].Relation = "correct"
	c.Items[0].Supersedes = []string{b.Items[0].ID}
	c.Items[0].RelatedItemIDs = []string{a.Items[0].ID}
	if err := ValidateStructuredMemory(c, r3, []StructuredMemory{a, b}); err != nil {
		t.Fatal(err)
	}
	r4, d := memoryFixture("取消电脑预算限制", 4)
	d.Items[0].Operation = "revoke"
	d.Items[0].Relation = "revoke"
	d.Items[0].Supersedes = []string{c.Items[0].ID}
	if err := ValidateStructuredMemory(d, r4, []StructuredMemory{a, b, c}); err != nil {
		t.Fatal(err)
	}
	r5, e := memoryFixture("电脑预算3000", 5)
	e.Items[0].RelatedItemIDs = []string{d.Items[0].ID}
	if err := ValidateStructuredMemory(e, r5, []StructuredMemory{a, b, c, d}); err != nil {
		t.Fatal(err)
	}
}
func TestStructuredMemorySourceAndScopeGuards(t *testing.T) {
	_, a := memoryFixture("电脑预算3000", 1)
	r, b := memoryFixture("电脑预算改4000", 2)
	b.Items[0].Operation = "correct"
	b.Items[0].Relation = "correct"
	b.Items[0].Supersedes = []string{a.Items[0].ID}
	for _, tc := range []struct {
		name   string
		mutate func(*StructuredMemory)
	}{
		{"different_task", func(m *StructuredMemory) { m.Items[0].Scope = "m2" }},
		{"different_target", func(m *StructuredMemory) { m.Items[0].Target = "手机" }},
		{"forged_quote", func(m *StructuredMemory) { m.Items[0].Quote = "用户明确不要苹果" }},
		{"assistant_to_user", func(m *StructuredMemory) {
			m.Start = len([]rune(r.UserQuery))
			m.End = StructuredSourceLength(r)
			m.Items[0].Quote = r.FinalAnswer
		}},
		{"uncertain_relation", func(m *StructuredMemory) { m.Items[0].Relation = "uncertain"; m.Items[0].Status = "uncertain" }},
		{"wrong_source", func(m *StructuredMemory) { m.SourceRunID = "foreign" }},
		{"older_source_late_summary", func(m *StructuredMemory) {
			m.OccurredAt = a.OccurredAt.Add(-time.Hour)
			m.UpdatedAt = time.Now().Add(time.Hour)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := b
			copy.Items = append([]StructuredMemoryItem{}, b.Items...)
			tc.mutate(&copy)
			if ValidateStructuredMemory(copy, r, []StructuredMemory{a}) == nil {
				t.Fatal("unsafe memory accepted")
			}
		})
	}
	// Separate task budgets coexist instead of being implicitly linked.
	r3, c := memoryFixture("手机预算3000", 3)
	c.Items[0].Scope = r3.MessageID
	c.Items[0].Target = "手机"
	c.Items[0].Relation = "different_scope"
	if err := ValidateStructuredMemory(c, r3, []StructuredMemory{a}); err != nil {
		t.Fatal(err)
	}
	r4, d := memoryFixture("改回去", 4)
	d.Items[0].Status = "uncertain"
	d.Items[0].Relation = "uncertain"
	if err := ValidateStructuredMemory(d, r4, []StructuredMemory{a}); err != nil {
		t.Fatal(err)
	}
}
func TestStructuredMemoryChunkCoverageAndSpeaker(t *testing.T) {
	r, _ := memoryFixture(strings.Repeat("预算约束", 2000), 1)
	offset := 0
	seenUser, seenAssistant := false, false
	for offset < StructuredSourceLength(r) {
		speaker, chunk, end := StructuredSourceChunk(r, offset, 256)
		if chunk == "" || end <= offset || len([]rune(chunk)) > 256 {
			t.Fatal(offset, end)
		}
		if speaker == "user" {
			seenUser = true
		} else {
			seenAssistant = true
		}
		offset = end
	}
	if !seenUser || !seenAssistant {
		t.Fatal("speaker evidence lost")
	}
}

func TestStructuredMemorySameSecondUsesOriginalMessageOrder(t *testing.T) {
	r1, a := memoryFixture("电脑预算3000", 1)
	r2, b := memoryFixture("电脑预算改4000", 2)
	r2.CreatedAt = r1.CreatedAt
	b.OccurredAt = r2.CreatedAt
	b.SourceHash = StructuredSourceHash(r2)
	b.Items[0].Operation = "correct"
	b.Items[0].Relation = "correct"
	b.Items[0].Supersedes = []string{a.Items[0].ID}
	a.UpdatedAt = time.Now().Add(time.Hour)
	if e := ValidateStructuredMemory(b, r2, []StructuredMemory{a}); e != nil {
		t.Fatal(e)
	}
}
