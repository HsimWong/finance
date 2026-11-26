package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 点菜回归测试：创建（含图片）→ 列表 → 标记已做 → 删除并回收图片。
// 全程 t.TempDir()，不碰 data/finance.db。

type okResponse[T any] struct {
	OK   bool `json:"ok"`
	Data T    `json:"data"`
}

func decodeOK[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var out okResponse[T]
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解包失败: %v | %s", err, rec.Body.String())
	}
	if !out.OK {
		t.Fatalf("响应失败: %s", rec.Body.String())
	}
	return out.Data
}

func countRows(t *testing.T, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDishWishLifecycle(t *testing.T) {
	dir := t.TempDir()
	var err error
	db, err = openDB(filepath.Join(dir, "finance.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var memberID int64
	if err := db.QueryRow(`SELECT id FROM members ORDER BY id LIMIT 1`).Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	shotsBefore := countRows(t, `SELECT COUNT(*) FROM screenshots`)

	// multipart 上传：菜名 + 备注 + 成员 + 1x1 PNG
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFAAH/q842iQAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("title", "红烧肉")
	_ = mw.WriteField("note", "周末做")
	_ = mw.WriteField("member_id", strconv.FormatInt(memberID, 10))
	part, err := mw.CreateFormFile("file", "dish.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(png)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/dishes", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	created := decodeOK[DishWish](t, func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handleCreateDish(rec, req)
		return rec
	}())
	if created.ID == 0 || created.Title != "红烧肉" || created.ImageID == nil {
		t.Fatalf("创建结果异常: %+v", created)
	}
	if created.Status != "want" || created.MemberName == "" {
		t.Fatalf("默认状态/成员名异常: %+v", created)
	}
	if got := countRows(t, `SELECT COUNT(*) FROM screenshots`); got != shotsBefore+1 {
		t.Fatalf("图片应入库，截图数 %d → %d", shotsBefore, got)
	}

	list := decodeOK[[]DishWish](t, func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handleListDishes(rec, httptest.NewRequest(http.MethodGet, "/api/dishes", nil))
		return rec
	}())
	if len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("列表异常: %+v", list)
	}

	statusBody := strings.NewReader(`{"status":"done"}`)
	updated := decodeOK[DishWish](t, func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPatch, "/api/dishes/"+strconv.FormatInt(created.ID, 10)+"/status", statusBody)
		req.SetPathValue("id", strconv.FormatInt(created.ID, 10))
		handleUpdateDishStatus(rec, req)
		return rec
	}())
	if updated.Status != "done" || updated.DoneAt == "" {
		t.Fatalf("标记已做失败: %+v", updated)
	}

	decodeOK[map[string]any](t, func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodDelete, "/api/dishes/"+strconv.FormatInt(created.ID, 10), nil)
		req.SetPathValue("id", strconv.FormatInt(created.ID, 10))
		handleDeleteDish(rec, req)
		return rec
	}())
	if got := countRows(t, `SELECT COUNT(*) FROM dish_wishes`); got != 0 {
		t.Fatalf("删除后菜品数应为 0，实际 %d", got)
	}
	if got := countRows(t, `SELECT COUNT(*) FROM screenshots`); got != shotsBefore {
		t.Fatalf("删除后应回收图片，截图数 %d → %d（原 %d）", shotsBefore+1, got, shotsBefore)
	}
}
