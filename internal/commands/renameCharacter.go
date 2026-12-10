package commands

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"github.com/slazurin/maple-culvert-tracker/internal/api/helpers"
	"github.com/slazurin/maple-culvert-tracker/internal/db"
)

var renameMinNameLength = 3

func renameCharacter(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	}); err != nil {
		log.Println("renameCharacter: failed to acknowledge interaction:", err)
		return
	}
	var currentName, newName string
	var skipNameCheck bool
	for _, option := range i.ApplicationCommandData().Options {
		switch option.Name {
		case "character-name":
			currentName = strings.TrimSpace(option.StringValue())
		case "new-name":
			newName = strings.TrimSpace(option.StringValue())
		case "skip-name-check":
			skipNameCheck = option.BoolValue()
		}
	}
	message, err := renameCharacterByName(context.Background(), db.DB, currentName, newName, skipNameCheck)
	if err != nil {
		log.Println("renameCharacter:", err)
		message = "Could not rename the tracked character. Please try again later."
	}
	if _, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Content:         &message,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}); err != nil {
		log.Println("renameCharacter: failed to report result:", err)
	}
}

func renameCharacterByName(ctx context.Context, database *sql.DB, currentName, newName string, skipNameCheck bool) (string, error) {
	if currentName == "" || utf8.RuneCountInString(newName) < renameMinNameLength {
		return "Enter the current name and a new name of at least three characters.", nil
	}

	var id int64
	var matches int
	var storedName string
	err := database.QueryRowContext(ctx, `
		SELECT id, maple_character_name, count(*) OVER () FROM characters
		WHERE lower(maple_character_name) = lower($1) LIMIT 1`, currentName).Scan(&id, &storedName, &matches)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Sprintf("Tracked character %q was not found.", currentName), nil
	}
	if err != nil {
		return "", err
	}
	if matches > 1 {
		return fmt.Sprintf("More than one tracked character matches %q. Select the character in the web app.", currentName), nil
	}

	storedNewName, err := helpers.RenameCharacter(ctx, database, id, storedName, newName, skipNameCheck)
	switch {
	case err == nil:
		return fmt.Sprintf("Renamed %q to %q.", storedName, storedNewName), nil
	case errors.Is(err, helpers.ErrRenameDuplicateName),
		errors.Is(err, helpers.ErrRenameSecondaryConflict),
		errors.Is(err, helpers.ErrRenameRankings),
		errors.Is(err, helpers.ErrRenameCharacterNotFound):
		return err.Error(), nil
	default:
		return "", err
	}
}
