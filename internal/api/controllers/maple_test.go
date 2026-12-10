package controllers

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/slazurin/maple-culvert-tracker/internal/db"
)

func TestRenameCharacterSecondaryConflict(t *testing.T) {
	dsn := os.Getenv("SECONDARY_CHARACTERS_TEST_DSN")
	if dsn == "" {
		t.Skip("set SECONDARY_CHARACTERS_TEST_DSN to run against a disposable PostgreSQL database")
	}
	database, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	database.SetMaxOpenConns(1) // Keep the temporary tables on one connection.
	if _, err := database.Exec(`
		CREATE TEMP TABLE characters (id bigint PRIMARY KEY, maple_character_name text NOT NULL);
		CREATE TEMP TABLE secondary_characters (character_id bigint REFERENCES characters(id), maple_character_name text NOT NULL);
		INSERT INTO characters VALUES (1, 'Main'), (2, 'OtherMain');
		INSERT INTO secondary_characters VALUES (1, 'OwnAlt'), (2, 'OtherAlt');
	`); err != nil {
		t.Fatal(err)
	}
	originalDB := db.DB
	db.DB = database
	t.Cleanup(func() { db.DB = originalDB })

	router := gin.New()
	router.POST("/rename", (MapleController{}).POSTRename)
	for _, tc := range []struct {
		name, conflict, persistedName string
		status                        int
	}{
		{"otheralt", "OtherAlt", "Main", http.StatusConflict},
		{"OwnAlt", "OwnAlt", "Main", http.StatusConflict},
		{"OtherAIt", "OtherAlt", "Main", http.StatusConflict},
		{"OwnAIt", "", "OwnAIt", http.StatusOK},
		{"NewMain", "", "NewMain", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"character_id":1,"new_name":%q,"bypass_name_check":true}`, tc.name)
			req := httptest.NewRequest(http.MethodPost, "/rename", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.conflict) {
				t.Fatalf("got HTTP %d %s, want HTTP %d containing %q", response.Code, response.Body, tc.status, tc.conflict)
			}
			var persistedName string
			if err := database.QueryRow(`SELECT maple_character_name FROM characters WHERE id = 1`).Scan(&persistedName); err != nil {
				t.Fatal(err)
			}
			if persistedName != tc.persistedName {
				t.Fatalf("stored name is %q, want %q", persistedName, tc.persistedName)
			}
		})
	}
}
