package main

import "strings"

type profileIntro struct {
	step, first int
	draft       string
	profile     userProfile
}

func (c *chatWindow) offerProfile() bool {
	return !c.profileDismissed && c.profile.UserName == "" && c.profile.UserNotes == ""
}

func (c *chatWindow) startIntro() {
	c.welcomeHover, c.welcomePressed = 0, 0
	if c.keyOpen {
		c.closeKeyPanel()
	}
	c.intro = profileIntro{step: 1, first: len(c.entries), draft: getWindowText(c.hInput), profile: c.profile}
	c.setInputText("")
	c.askProfile("")
}

func (c *chatWindow) askProfile(hint string) {
	choice := func(key string) replyChoice { return replyChoice{T("profile." + key), key} }
	skip, cancel := choice("skip"), replyChoice{T("chat.cancel"), "cancel"}
	switch c.intro.step {
	case 1:
		c.localReply(hint+T("profile.ask_form"), nil, choice("informal"), choice("formal"), skip, choice("later"), cancel)
	case 2:
		c.localReply(T("profile.ask_name"), nil, choice("anonymous"), skip, cancel)
	case 3:
		c.localReply(hint+T("profile.ask_notes"), nil, choice("done"), skip, cancel)
	}
	setFocus(c.hInput)
}

func (c *chatWindow) cancelIntro() {
	if c.intro.step == 0 {
		return
	}
	old := c.intro
	c.intro = profileIntro{}
	c.entries = c.entries[:min(old.first, len(c.entries))]
	c.renderTranscript()
	c.setInputText(old.draft)
}

func (c *chatWindow) introChoice(action string) {
	switch action {
	case "later":
		if c.mascot != nil && c.mascot.settings != nil {
			if _, err := c.mascot.settings.update(func(s *appSettings) { s.ProfilePromptDismissed = true }); err != nil {
				c.askProfile(T("profile.failed") + "\n")
				return
			}
		}
		c.profileDismissed = true
		c.panelCommand(idReturn)
	case "cancel":
		c.panelCommand(idReturn)
	case "formal", "informal":
		c.intro.profile.AddressForm = action
		c.advanceIntro("")
	case "anonymous", "skip":
		c.advanceIntro("")
	case "done":
		c.advanceIntro(strings.TrimSpace(getWindowText(c.hInput)))
	}
}

func (c *chatWindow) introInput() {
	if c.intro.step == 1 {
		return
	}
	if text := strings.TrimSpace(getWindowText(c.hInput)); text != "" {
		c.advanceIntro(text)
	}
}

func (c *chatWindow) advanceIntro(text string) {
	a := &c.intro
	if a.step < 3 {
		if a.step == 2 && text != "" {
			a.profile.UserName = text
		}
		a.step++
		c.setInputText("")
		c.askProfile("")
		return
	}
	p := a.profile
	if text != "" {
		p.UserNotes = strings.ReplaceAll(text, "\r\n", "\n")
	}
	if c.saveProfile(p) != nil {
		c.askProfile(T("profile.failed") + "\n")
		return
	}
	draft := a.draft
	c.intro = profileIntro{}
	c.setInputText(draft)
	greeting := T("chat.greeting")
	if c.profile.UserName != "" {
		greeting = T("chat.greeting_named", c.profile.UserName)
	}
	c.localReply(greeting+"\n"+T("profile.edit_later"), nil)
	setFocus(c.hInput)
}
