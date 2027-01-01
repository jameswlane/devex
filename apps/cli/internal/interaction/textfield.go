package interaction

import (
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/rivo/uniseg"
)

// DropLastCharacter returns text without its last character as people see it:
// a letter goes with its combining accents, and an emoji made of several goes
// as one.
func DropLastCharacter(text string) string {
	last := 0
	for characters := uniseg.NewGraphemes(text); characters.Next(); {
		last, _ = characters.Positions()
	}
	return text[:last]
}

// PrepareBackspace makes a Backspace remove a whole character from input,
// which by itself removes one code point. Call it before passing msg to input.
// It leaves one code point of the character at the cursor for input to remove,
// and does nothing for other messages.
func PrepareBackspace(input *textinput.Model, msg tea.Msg) {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok || !key.Matches(press, input.KeyMap.DeleteCharacterBackward) {
		return
	}
	value, cursor := []rune(input.Value()), input.Position()
	start, end := 0, 0
	// The arrow keys move by code point, so the cursor can be inside a character.
	for characters := uniseg.NewGraphemes(string(value)); end < cursor && characters.Next(); {
		start, end = end, end+len(characters.Runes())
	}
	if end-start < 2 {
		return
	}
	input.SetValue(string(value[:start+1]) + string(value[end:]))
	input.SetCursor(start + 1)
}
