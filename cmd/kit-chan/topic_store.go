package main

import (
	"os"
	"slices"
	"strings"
	"time"
)

const (
	maxTopicTitleRunes        = 64
	maxTopicIconRunes         = 4
	maxTopicInstructionsRunes = 1500
	maxTopicNotebookRunes     = 3500
)

type topicMetaPatch struct {
	Title          *string
	Icon           *string
	Pinned         *bool
	Instructions   *string
	Notebook       *string
	IsTopic        *bool
	EnabledPlugins *[]string
}

func topicText(s string, limit int) string {
	r := []rune(strings.TrimSpace(RedactOutgoingText(s)))
	return string(r[:min(len(r), limit)])
}

func (a *chatSession) sanitizeTopicMeta() {
	if a.IsTopic {
		a.Title = topicText(a.Title, maxTopicTitleRunes)
	} else {
		a.Title = RedactOutgoingText(a.Title)
	}
	a.Icon = topicText(a.Icon, maxTopicIconRunes)
	a.Instructions = topicText(a.Instructions, maxTopicInstructionsRunes)
	a.Notebook = topicText(a.Notebook, maxTopicNotebookRunes)
	for i, name := range a.EnabledPlugins {
		a.EnabledPlugins[i] = RedactOutgoingText(name)
	}
}

func (hs *historyStore) createTopic(title, icon, instructions string, pinned bool) (string, error) {
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return "", err
	}
	d.add()
	a := d.active()
	a.IsTopic, a.Pinned = true, pinned
	a.Title, a.Icon, a.Instructions = title, icon, instructions
	if err := hs.writeLocked(&d); err != nil {
		return "", err
	}
	return a.ID, nil
}

func (hs *historyStore) updateTopicMeta(id string, patch topicMetaPatch) error {
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return err
	}
	a := d.byID(id)
	if a == nil {
		return os.ErrNotExist
	}
	a.UpdatedAt = time.Now()
	if patch.IsTopic != nil {
		a.IsTopic = *patch.IsTopic
	}
	if patch.Pinned != nil {
		a.Pinned = *patch.Pinned
	}
	if patch.Title != nil {
		a.Title = topicText(*patch.Title, maxTopicTitleRunes)
	}
	if patch.Icon != nil {
		a.Icon = *patch.Icon
	}
	if patch.Instructions != nil {
		a.Instructions = *patch.Instructions
	}
	if patch.EnabledPlugins != nil {
		a.EnabledPlugins = slices.Clone(*patch.EnabledPlugins)
	}
	if patch.Notebook != nil {
		a.Notebook = *patch.Notebook
		a.NotebookUpdatedAt = a.UpdatedAt
		a.NotebookMsgCount = len(a.Messages)
	}
	return hs.writeLocked(&d)
}

type notebookVersion struct {
	at   time.Time
	text string
}

func (hs *historyStore) updateTopicNotebookIfExpected(id string, expectedMsgCount int, newNotebook string, newMsgCount int, expectedVersion ...notebookVersion) (bool, error) {
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return false, err
	}
	a := d.byID(id)
	if a == nil || !a.IsTopic || a.NotebookMsgCount != expectedMsgCount || newMsgCount < expectedMsgCount {
		return false, nil
	}
	// Manual edits may leave the cursor unchanged when already caught up.
	if len(expectedVersion) > 0 && (!a.NotebookUpdatedAt.Equal(expectedVersion[0].at) || a.Notebook != expectedVersion[0].text) {
		return false, nil
	}
	a.Notebook = newNotebook
	a.NotebookMsgCount = newMsgCount
	a.NotebookUpdatedAt = time.Now()
	if err := hs.writeLocked(&d); err != nil {
		return false, err
	}
	return true, nil
}

func (hs *historyStore) listTopics() []chatSession {
	return slices.DeleteFunc(hs.listSessions(), func(a chatSession) bool { return !a.IsTopic })
}

func (hs *historyStore) listPinnedTopics() []chatSession {
	return slices.DeleteFunc(hs.listTopics(), func(a chatSession) bool { return !a.Pinned })
}

func (hs *historyStore) deleteTopic(id string) error {
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(d.Sessions, func(a chatSession) bool { return a.ID == id && a.IsTopic })
	if i < 0 {
		return os.ErrNotExist
	}
	d.Sessions = slices.Delete(d.Sessions, i, i+1)
	if len(d.Sessions) == 0 {
		d.add()
	} else if d.Active == id {
		newest := &d.Sessions[0]
		for i := range d.Sessions {
			if d.Sessions[i].UpdatedAt.After(newest.UpdatedAt) {
				newest = &d.Sessions[i]
			}
		}
		d.Active = newest.ID
	}
	return hs.writeLocked(&d)
}

// Each read decodes a fresh snapshot, including the complete archive.
func (hs *historyStore) sessionByID(id string) (chatSession, bool) {
	d, err := hs.read()
	if a := d.byID(id); err == nil && a != nil {
		return *a, true
	}
	return chatSession{}, false
}
