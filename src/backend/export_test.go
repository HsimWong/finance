package main

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// 导出回归测试：全部表 zip、单表 CSV、中文表头、金额换算、未知表报错。
// 全程 t.TempDir()，不碰 data/finance.db。
func TestExportCSV(t *testing.T) {
	dir := t.TempDir()
	var err error
	db, err = openDB(filepath.Join(dir, "finance.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 造一笔已知金额的流水，验证分→元换算与关联名称展开。
	if _, err := db.Exec(`INSERT INTO entries(type, amount_cents, occurred_at, note, source, created_at, updated_at)
		VALUES('expense', 3322, '2026-11-13T20:36:00', '导出测试', 'manual', '2026-11-13T20:36:00', '2026-11-13T20:36:00')`); err != nil {
		t.Fatal(err)
	}

	t.Run("表清单", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handleExportTables(rec, httptest.NewRequest(http.MethodGet, "/api/export/tables", nil))
		list := decodeOK[[]map[string]string](t, rec)
		if len(list) < 10 {
			t.Fatalf("表清单过少: %d", len(list))
		}
	})

	t.Run("单表CSV", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handleExportCSV(rec, httptest.NewRequest(http.MethodGet, "/api/export/csv?table=entries", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.HasPrefix(rec.Body.String(), "\xEF\xBB\xBF") {
			t.Fatal("缺少 UTF-8 BOM")
		}
		body := rec.Body.String()
		body = strings.TrimPrefix(body, "\xEF\xBB\xBF") // 解析时去掉 BOM，接口本身要带
		rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) < 2 || rows[0][0] != "ID" || rows[0][2] != "金额(元)" {
			t.Fatalf("表头不对: %v", rows[0])
		}
		found := false
		for _, r := range rows[1:] {
			if len(r) > 2 && r[2] == "33.22" {
				found = true
			}
		}
		if !found {
			t.Fatal("没找到 33.22 元那笔流水")
		}
	})

	t.Run("全部zip", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handleExportCSV(rec, httptest.NewRequest(http.MethodGet, "/api/export/csv", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
			t.Fatalf("Content-Type=%s", ct)
		}
		zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		for _, f := range zr.File {
			if strings.HasSuffix(f.Name, ".csv") {
				want++
			}
		}
		if want < 10 {
			t.Fatalf("zip 内 CSV 太少: %d", want)
		}
	})

	t.Run("未知表", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handleExportCSV(rec, httptest.NewRequest(http.MethodGet, "/api/export/csv?table=nope", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("期望 404，实际 %d", rec.Code)
		}
	})
}
