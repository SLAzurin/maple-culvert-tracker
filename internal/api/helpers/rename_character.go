package helpers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"
	"github.com/slazurin/maple-culvert-tracker/internal/apiredis"
	cmdhelpers "github.com/slazurin/maple-culvert-tracker/internal/commands/helpers"
)

var (
	ErrRenameDuplicateName     = errors.New("duplicate character name")
	ErrRenameRankings          = errors.New("could not verify name in official rankings")
	ErrRenameCharacterNotFound = errors.New("the tracked character could not be found with its current name")
	ErrRenameSecondaryConflict = errors.New("the new name conflicts with secondary character")
)

// RenameCharacter returns the stored spelling. A nonempty currentName guards
// a name-based rename against a concurrent change to the selected character.
func RenameCharacter(ctx context.Context, database *sql.DB, characterID int64, currentName, newName string, skipNameCheck bool) (string, error) {
	var duplicate bool
	err := database.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM characters WHERE maple_character_name = $1)`, newName).Scan(&duplicate)
	if err != nil {
		return "", err
	}
	if duplicate {
		return "", ErrRenameDuplicateName
	}
	if !skipNameCheck {
		region := apiredis.OPTIONAL_CONF_MAPLE_REGION.GetWithDefault(apiredis.RedisDB, "na")
		character, err := FetchCharacterData(newName, region)
		if err != nil {
			return "", fmt.Errorf("%w (%w)", ErrRenameRankings, err)
		}
		newName = character.CharacterName
	}

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Adding a secondary takes a SHARE lock on characters before validating its name.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE characters IN ROW EXCLUSIVE MODE`); err != nil {
		return "", err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT maple_character_name, lower(maple_character_name) = lower($1), character_id = $2
		FROM secondary_characters`, newName, characterID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	ocrName := cmdhelpers.NormalizeGPQName(newName)
	for rows.Next() {
		var name string
		var sameName, sameParent bool
		if err := rows.Scan(&name, &sameName, &sameParent); err != nil {
			return "", err
		}
		if sameName || (!sameParent && cmdhelpers.NormalizeGPQName(name) == ocrName) {
			return "", fmt.Errorf("%w %q", ErrRenameSecondaryConflict, name)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE characters SET maple_character_name = $1
		WHERE id = $2 AND ($3 = '' OR maple_character_name = $3)`, newName, characterID, currentName)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return "", ErrRenameDuplicateName
		}
		return "", err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if updated == 0 {
		return "", ErrRenameCharacterNotFound
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return newName, nil
}
