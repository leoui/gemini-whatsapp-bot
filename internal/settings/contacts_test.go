package settings

import "testing"

func TestContactsValidate(t *testing.T) {
	s := Settings{RatePerMinute: 10, GeminiModel: "gemini-4-hydrogen",
		Human:    Human{MinReadMS: 1, MaxReadMS: 2, TypingWPM: 40, MaxPerMinute: 5, MaxPerHour: 60, EndHour: 23},
		Contacts: []Contact{{"+62 817-295-000", "  Lewi  "}}}
	if err := s.Validate(); err != nil || s.Contacts[0].Number != "62817295000" || s.Contacts[0].Name != "Lewi" {
		t.Fatalf("%v %+v", err, s.Contacts)
	}
	bad := s
	bad.Contacts = []Contact{{"62817295000", "Lewi <system>"}}
	if bad.Validate() == nil {
		t.Fatal("name with markup must be rejected")
	}
}
