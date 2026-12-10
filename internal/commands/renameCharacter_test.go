package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestRenameCharacterCommandRegistration(t *testing.T) {
	var command *discordgo.ApplicationCommand
	for _, candidate := range Commands {
		if candidate.Name == "rename-character" {
			command = candidate
			break
		}
	}
	if command == nil || CommandHandlers["rename-character"] == nil || len(command.Options) != 3 {
		t.Fatal("expected rename-character to have a handler and three options")
	}
	for idx, want := range []string{"character-name", "new-name", "skip-name-check"} {
		option := command.Options[idx]
		wantType := discordgo.ApplicationCommandOptionString
		if idx == 2 {
			wantType = discordgo.ApplicationCommandOptionBoolean
		}
		if option.Name != want || option.Type != wantType || option.Required != (idx < 2) {
			t.Errorf("unexpected option for %q: %+v", want, option)
		}
	}
}

func TestRenameCharacterByNameDatabase(t *testing.T) {
	database := openSecondaryCharacterTestDB(t)
	execSecondaryTestSQL(t, database, `INSERT INTO secondary_characters VALUES (1, 'OwnAlt'), (2, 'OtherAlt')`)
	for _, tc := range []struct{ current, newName, message string }{
		{"Missing", "NewName", "was not found"},
		{"MainChar", "Inactive", "duplicate character name"},
		{"MainChar", "ownalt", `conflicts with secondary character "OwnAlt"`},
		{"MainChar", "OtherAIt", `conflicts with secondary character "OtherAlt"`},
		{"mainchar", "NewName", `Renamed "MainChar" to "NewName".`},
	} {
		message, err := renameCharacterByName(context.Background(), database, tc.current, tc.newName, true)
		if err != nil || !strings.Contains(message, tc.message) {
			t.Fatalf("renaming %q to %q got (%q, %v), want %q", tc.current, tc.newName, message, err, tc.message)
		}
	}
	var name, secondary, discordUserID string
	var score int
	err := database.QueryRow(`SELECT c.maple_character_name, s.maple_character_name, c.discord_user_id, scores.score
		FROM characters c JOIN secondary_characters s ON s.character_id = c.id
		JOIN character_culvert_scores scores ON scores.character_id = c.id
		WHERE c.id = 1`).Scan(&name, &secondary, &discordUserID, &score)
	if err != nil || name != "NewName" || secondary != "OwnAlt" || discordUserID != "10" || score != 12345 {
		t.Fatalf("tracked character after rename = (%q, %q, %q, %d), error %v", name, secondary, discordUserID, score, err)
	}
}
