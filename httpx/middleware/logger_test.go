package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAddLogAttrsAppearOnAccessLine(t *testing.T) {
	var logs bytes.Buffer
	router := gin.New()
	router.Use(Logger(slog.New(slog.NewTextHandler(&logs, nil)), ""))
	router.Use(func(c *gin.Context) {
		AddLogAttrs(c, slog.String("caller", "geo"))
		c.Next()
	})
	router.GET("/", func(c *gin.Context) {
		AddLogAttrs(c, slog.String("tenant_id", "t1"), slog.Int("items", 3))
		AddLogAttrs(c) // no fields: a no-op
		c.Status(http.StatusOK)
	})

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	line := logs.String()
	if strings.Count(line, "\n") != 1 {
		t.Fatalf("want one access-log line, got:\n%s", line)
	}
	if !strings.Contains(line, "caller=geo tenant_id=t1 items=3") {
		t.Errorf("added fields missing or out of order:\n%s", line)
	}
}

func TestAccessLineUnchangedWithoutAddLogAttrs(t *testing.T) {
	var logs bytes.Buffer
	router := gin.New()
	router.Use(Logger(slog.New(slog.NewTextHandler(&logs, nil)), ""))
	router.GET("/", func(c *gin.Context) { c.Status(http.StatusOK) })

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if !strings.HasSuffix(strings.TrimSpace(logs.String()), "user-agent=\"\"") {
		t.Errorf("the line should end with the standard fields:\n%s", logs.String())
	}
}

func TestAddLogAttrsWithoutLoggerIsHarmless(t *testing.T) {
	router := gin.New()
	router.GET("/", func(c *gin.Context) {
		AddLogAttrs(c, slog.String("caller", "geo"))
		c.Status(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("status %d", rec.Code)
	}
}
