package controllers

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/gin-gonic/gin"
	"github.com/slazurin/maple-culvert-tracker/internal/api/helpers"
	"github.com/slazurin/maple-culvert-tracker/internal/apiredis"
	cmdhelpers "github.com/slazurin/maple-culvert-tracker/internal/commands/helpers"
	"github.com/slazurin/maple-culvert-tracker/internal/data"
	"github.com/slazurin/maple-culvert-tracker/internal/db"
)

type MapleController struct{}

type postRenameBody struct {
	NewName         string `json:"new_name"`
	CharacterID     int    `json:"character_id"`
	BypassNameCheck bool   `json:"bypass_name_check"`
}

type linkDiscordBody struct {
	DiscordUserID   string `json:"discord_user_id"`
	CharacterName   string `json:"character_name"`
	Link            bool   `json:"link"`
	BypassNameCheck bool   `json:"bypass_name_check"`
}

func (MapleController) GETCharacters(c *gin.Context) {
	discordIDs, err := apiredis.DATA_DISCORD_MEMBERS.Get(apiredis.RedisDB)
	if err != nil {
		log.Println("Valkey ERROR GETCharacters", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "Valkey failed.",
		})
		return
	}

	var discordIDsSlice []data.WebGuildMember
	err = json.Unmarshal([]byte(discordIDs), &discordIDsSlice)
	if err != nil {
		log.Println("JSON ERROR GETCharacters", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "JSON failed.",
		})
		return
	}

	// map discordIDsSlice to map based on discord id as key
	discordIDMap := make(map[string]struct{})
	for _, v := range discordIDsSlice {
		discordIDMap[v.DiscordUserID] = struct{}{}
	}
	discordIDMap["2"] = struct{}{}

	rows, err := db.DB.Query("SELECT id, maple_character_name, discord_user_id FROM characters WHERE discord_user_id != '1';")
	if err != nil {
		log.Println("DB ERROR GETCharacters", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "DB failed.",
		})
		return
	}
	defer rows.Close()
	result := []struct {
		CharacterID   int    `json:"character_id"`
		CharacterName string `json:"character_name"`
		DiscordUserID string `json:"discord_user_id"`
	}{}
	for rows.Next() {
		r := struct {
			CharacterID   int    `json:"character_id"`
			CharacterName string `json:"character_name"`
			DiscordUserID string `json:"discord_user_id"`
		}{}
		rows.Scan(&r.CharacterID, &r.CharacterName, &r.DiscordUserID)
		if _, ok := discordIDMap[r.DiscordUserID]; ok {
			result = append(result, r)
		}
	}
	c.AbortWithStatusJSON(http.StatusOK, result)
}

func (MapleController) POSTCulvert(c *gin.Context) {
	body := data.POSTCulvertBody{}
	if err := c.BindJSON(&body); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}
	thisWeek := time.Now()
	thisReset := cmdhelpers.GetCulvertResetDate(thisWeek)
	var err error
	if body.Week != "" {
		thisWeek, err = time.Parse(time.DateOnly, body.Week)
		if err != nil || thisWeek.Weekday() != cmdhelpers.GetCulvertResetDay(thisWeek) {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"error": "Date incorrectly formatted or isn't a culvert reset day.",
			})
			return
		}
	}
	thisWeek = cmdhelpers.GetCulvertResetDate(thisWeek)
	thisWeekStr := thisWeek.Format(time.DateOnly)
	shouldNotifyScoreUpdated := false
	if body.IsNew {
		// Check if we should notify the involved channels if the insert is successful
		if thisReset.Format(time.DateOnly) == thisWeek.Format(time.DateOnly) {
			shouldNotifyScoreUpdated = true
			rows, err := db.DB.Query("SELECT id FROM character_culvert_scores WHERE culvert_date = $1 AND score > 0 ORDER BY score DESC LIMIT 1", thisReset.Format(time.DateOnly))
			if err != nil {
				log.Println("DB ERROR ShouldNotifyScoreUpdated", err)
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
					"error": "DB failed.",
				})
				return
			}
			if rows.Next() {
				shouldNotifyScoreUpdated = false
			}
			rows.Close()
		}
		query := ""
		args := []any{}
		d := 1
		for _, v := range body.Payload {
			query += fmt.Sprintf("($%d,'%s',$%d),", d, thisWeekStr, d+1)
			d += 2
			args = append(args, v.CharacterID, v.Score)
		}
		query = "INSERT INTO character_culvert_scores (character_id, culvert_date, score) VALUES " + query[:len(query)-1]
		_, err = db.DB.Exec(query, args...)
	} else { //typically this should be a patch request
		tx, errtx := db.DB.BeginTx(context.Background(), nil)
		if errtx != nil {
			log.Println("DB ERROR tx POSTCulvert", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"error": "DB failed.",
			})
			return
		}
		for _, v := range body.Payload {
			_, err = tx.Exec("UPDATE character_culvert_scores SET score = $1 WHERE character_id = $2 AND culvert_date = $3", v.Score, v.CharacterID, thisWeekStr)
			if err != nil {
				log.Println("DB ERROR POSTCulvert", err)
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
					"error": "DB failed.",
				})
				tx.Rollback()
				return
			}
		}
		err = tx.Commit()
	}
	if err != nil {
		log.Println("DB ERROR POSTCulvert", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "DB failed.",
		})
		return
	}

	if shouldNotifyScoreUpdated {
		if DiscordSession != nil {
			serverID := c.GetString("discord_server_id")
			discordUserID := c.GetString("discord_user_id")
			var member *discordgo.Member
			if discordUserID != "" {
				member, _ = DiscordSession.GuildMember(serverID, discordUserID)
			}
			// If the user isn't found, error is not fatal.

			for _, key := range apiredis.MakeKeysSlice(apiredis.CONF_DISCORD_MEMBERS_MAIN_CHANNEL_ID) {
				if channelID := key.GetWithDefault(apiredis.RedisDB, ""); channelID != "" {
					message := "DID YOU MAKE ANY GAINS SINCE LAST WEEK?"
					if member != nil && member.User != nil && member.User.ID != "" {
						message = fmt.Sprintf("Thank you <@%s> for entering the culvert scores! %s", member.User.ID, message)
					} else {
						message = "The culvert scores have been updated! " + message
					}
					DiscordSession.ChannelMessageSend(channelID, message)
				}
			}
		} else {
			log.Fatalln("DiscordSession is nil when trying to notify score update completed!")
		}
	}

	go helpers.SendWeeklyDifferences(DiscordSession, db.DB, apiredis.RedisDB, thisWeek, apiredis.CONF_DISCORD_ADMIN_CHANNEL_ID.GetWithDefault(apiredis.RedisDB, ""), apiredis.CONF_DISCORD_MEMBERS_MAIN_CHANNEL_ID.GetWithDefault(apiredis.RedisDB, ""))

	c.AbortWithStatusJSON(http.StatusOK, gin.H{})
}

func (MapleController) GETCulvert(c *gin.Context) {
	thisWeek := time.Now()
	thisWeek = cmdhelpers.GetCulvertResetDate(thisWeek)
	lastWeek := cmdhelpers.GetCulvertPreviousDate(thisWeek)
	editableDays := []string{}
	for i := 0; i < 3; i++ {
		editableDays = append(editableDays, thisWeek.Format(time.DateOnly))
		thisWeek = cmdhelpers.GetCulvertPreviousDate(thisWeek)
	}
	week := c.Query("week")
	if week != "" {
		queryWeek, err := time.Parse(time.DateOnly, week)
		if err != nil || queryWeek.Weekday() != cmdhelpers.GetCulvertResetDay(queryWeek) {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"error": "Date format error... Probably not your fault. Also date must be a reset date.",
			})
			return
		}
		found := false
		for i := 0; i < len(editableDays); i++ {
			if week == editableDays[i] {
				found = true
				break
			}
		}
		if !found {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"error": "Date not editable.",
			})
			return
		}
		thisWeek = queryWeek
		lastWeek = cmdhelpers.GetCulvertPreviousDate(thisWeek)
	} else {
		thisWeek, _ = time.Parse(time.DateOnly, editableDays[0])
		// lastWeek was not manipulated
	}

	rows, err := db.DB.Query("SELECT character_id, culvert_date, score FROM character_culvert_scores WHERE culvert_date = $1 or culvert_date = $2 ORDER BY score DESC;", thisWeek, lastWeek)
	if err != nil {
		log.Println("DB ERROR GETCulvert", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "DB failed.",
		})
		return
	}
	defer rows.Close()
	result := []gin.H{}
	for rows.Next() {
		var charID int64
		var culvertDate time.Time
		var score int
		rows.Scan(&charID, &culvertDate, &score)
		result = append(result, gin.H{
			"character_id": charID,
			"culvert_date": culvertDate.Format(time.DateOnly),
			"score":        score,
		})
	}
	c.AbortWithStatusJSON(http.StatusOK, gin.H{
		"weeks": editableDays,
		"data":  result,
	})
}

func (MapleController) LinkDiscord(c *gin.Context) {
	body := linkDiscordBody{}
	if err := c.BindJSON(&body); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	charData, err := helpers.FetchCharacterData(body.CharacterName, apiredis.OPTIONAL_CONF_MAPLE_REGION.GetWithDefault(apiredis.RedisDB, "na"))
	if err != nil && !body.BypassNameCheck {
		c.AbortWithStatusJSON(http.StatusFailedDependency, gin.H{
			"error": err.Error(),
		})
		return
	}

	if charData == nil && !body.BypassNameCheck {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"error": "Character not found on official rankings",
		})
		return
	}

	if body.BypassNameCheck {
		charData = &data.PlayerRank{
			CharacterName: body.CharacterName,
		}
	}

	if body.Link {
		var rows *sql.Rows
		rows, err = db.DB.Query("SELECT discord_user_id, maple_character_name FROM characters WHERE maple_character_name = $1;", charData.CharacterName)
		if err != nil {
			log.Println("DB ERROR LinkDiscord check dupe name", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"error": "DB failed when checking for duplicate names.",
			})
			return
		}
		defer rows.Close()
		var realCharName string
		if rows.Next() {
			var discordid int64
			rows.Scan(&discordid, &realCharName)
			if discordid != 1 && body.DiscordUserID != "2" {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
					"error": "Found character with duplicate name. Please unlink it first.",
				})
				return
			}
		}
		if realCharName != "" && realCharName != charData.CharacterName {
			// charData.CharacterName = realCharName
			_, err = db.DB.Exec("UPDATE characters SET discord_user_id = $2, maple_character_name = $1 WHERE maple_character_name = $3", charData.CharacterName, body.DiscordUserID, realCharName)
		} else {
			_, err := db.DB.Exec("INSERT INTO characters (maple_character_name, discord_user_id) VALUES ($1, $2) ON CONFLICT (maple_character_name) DO UPDATE SET discord_user_id = $2", charData.CharacterName, body.DiscordUserID)
			if err != nil {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
					"error": "Failed to create new character in the database...",
				})
				return
			}
		}
	} else {
		body.DiscordUserID = "1"
		_, err = db.DB.Exec("UPDATE characters SET discord_user_id = $2 WHERE maple_character_name = $1", charData.CharacterName, body.DiscordUserID)
	}
	if err != nil {
		log.Println("DB ERROR LinkDiscord", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "DB failed.",
		})
		return
	}
	c.AbortWithStatusJSON(http.StatusOK, gin.H{})
}

func (MapleController) POSTRename(c *gin.Context) {
	body := postRenameBody{}
	if err := c.BindJSON(&body); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}
	var duplicate bool
	err := db.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM characters WHERE maple_character_name = $1)", body.NewName).Scan(&duplicate)
	if err != nil || duplicate {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "Duplicate name found...",
		})
		return
	}
	newName := body.NewName
	if !body.BypassNameCheck {
		charData, err := helpers.FetchCharacterData(body.NewName, apiredis.OPTIONAL_CONF_MAPLE_REGION.GetWithDefault(apiredis.RedisDB, "na"))
		if err != nil {
			c.AbortWithStatusJSON(http.StatusFailedDependency, gin.H{"error": err.Error()})
			return
		}
		if charData == nil {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "Character not found on official rankings"})
			return
		}
		newName = charData.CharacterName
	}

	conflict, err := renameTrackedCharacter(c.Request.Context(), db.DB, body.CharacterID, newName)
	if err != nil {
		log.Println("DB ERROR POSTRename", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "DB failed.",
		})
		return
	}
	if conflict != "" {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{
			"error": fmt.Sprintf("The new name conflicts with secondary character %q.", conflict),
		})
		return
	}
	c.AbortWithStatusJSON(http.StatusOK, gin.H{})
}

func renameTrackedCharacter(ctx context.Context, database *sql.DB, characterID int, newName string) (conflict string, err error) {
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
			return name, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE characters SET maple_character_name = $1 WHERE id = $2`, newName, characterID); err != nil {
		return "", err
	}
	return "", tx.Commit()
}
