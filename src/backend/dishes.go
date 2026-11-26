package main

import (
	"database/sql"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// 点菜（想吃的菜）：只记录成员想吃什么，不参与记账、库存或预算。
// 图片复用 screenshots 表的 BLOB 存储，避免再开一套上传/下载链路。

const (
	dishWant = "want"
	dishDone = "done"
)

type dishCreateInput struct {
	Title    string `json:"title"`
	Note     string `json:"note"`
	MemberID *int64 `json:"member_id"`
	Status   string `json:"status"`
}

func validDishStatus(s string) bool {
	return s == dishWant || s == dishDone
}

func queryDishList(extra string, args ...any) ([]DishWish, error) {
	where := "1=1"
	if extra != "" {
		where += " AND " + extra
	}
	rows, err := db.Query(`SELECT dw.id, dw.title, dw.note, dw.image_id, dw.member_id,
		COALESCE(m.name, ''), dw.status, dw.created_at, dw.updated_at, COALESCE(dw.done_at, '')
		FROM dish_wishes dw LEFT JOIN members m ON m.id = dw.member_id
		WHERE `+where+`
		ORDER BY CASE dw.status WHEN 'want' THEN 0 ELSE 1 END, dw.created_at DESC, dw.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DishWish, 0)
	for rows.Next() {
		var d DishWish
		var imageID, memberID sql.NullInt64
		if err := rows.Scan(&d.ID, &d.Title, &d.Note, &imageID, &memberID,
			&d.MemberName, &d.Status, &d.CreatedAt, &d.UpdatedAt, &d.DoneAt); err != nil {
			return nil, err
		}
		if imageID.Valid {
			v := imageID.Int64
			d.ImageID = &v
		}
		if memberID.Valid {
			v := memberID.Int64
			d.MemberID = &v
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func queryDishByID(id int64) (DishWish, error) {
	list, err := queryDishList("dw.id = ?", id)
	if err != nil {
		return DishWish{}, err
	}
	if len(list) == 0 {
		return DishWish{}, sql.ErrNoRows
	}
	return list[0], nil
}

func handleListDishes(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	var items []DishWish
	var err error
	if validDishStatus(status) {
		items, err = queryDishList("dw.status = ?", status)
	} else {
		items, err = queryDishList("")
	}
	if err != nil {
		writeErr(w, 500, "查询失败: %v", err)
		return
	}
	writeOK(w, items)
}

// handleCreateDish 接受 multipart（菜名/备注/成员/图片）或 JSON（无图片）。
func handleCreateDish(w http.ResponseWriter, r *http.Request) {
	var in dishCreateInput
	var data []byte
	var filename string

	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxScreenshotBytes+2<<20)
		if err := r.ParseMultipartForm(maxScreenshotBytes + 2<<20); err != nil {
			writeErr(w, 400, "解析上传失败（文件过大？）: %v", err)
			return
		}
		in.Title = r.FormValue("title")
		in.Note = r.FormValue("note")
		in.Status = r.FormValue("status")
		if s := strings.TrimSpace(r.FormValue("member_id")); s != "" {
			id, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				writeErr(w, 400, "成员参数无效")
				return
			}
			in.MemberID = &id
		}
		file, header, err := r.FormFile("file")
		if err == nil {
			defer file.Close()
			data, err = io.ReadAll(io.LimitReader(file, maxScreenshotBytes+1))
			if err != nil {
				writeErr(w, 400, "读取图片失败: %v", err)
				return
			}
			filename = header.Filename
		} else if err != http.ErrMissingFile {
			writeErr(w, 400, "读取图片失败: %v", err)
			return
		}
	} else if err := decodeJSON(r, &in); err != nil {
		writeErr(w, 400, "请求格式错误: %v", err)
		return
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		if len(data) > 0 {
			title = "想吃的菜"
		} else {
			writeErr(w, 400, "请填写菜名或上传图片")
			return
		}
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = dishWant
	}
	if !validDishStatus(status) {
		writeErr(w, 400, "状态只能是 want 或 done")
		return
	}
	if in.MemberID != nil {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM members WHERE id = ?`, *in.MemberID).Scan(&n); err != nil || n == 0 {
			writeErr(w, 400, "记账人不存在")
			return
		}
	}

	tx, err := db.Begin()
	if err != nil {
		writeErr(w, 500, "事务失败: %v", err)
		return
	}
	defer tx.Rollback()

	var imageID *int64
	if len(data) > 0 {
		id, _, err := insertScreenshot(tx, data, filename, "dish-wish")
		if err != nil {
			writeErr(w, 400, "%v", err)
			return
		}
		imageID = &id
	}
	now := nowText()
	var doneAt any
	if status == dishDone {
		doneAt = now
	}
	res, err := tx.Exec(`INSERT INTO dish_wishes(title, note, image_id, member_id, status, created_at, updated_at, done_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, title, strings.TrimSpace(in.Note), imageID, in.MemberID, status, now, now, doneAt)
	if err != nil {
		writeErr(w, 500, "保存失败: %v", err)
		return
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, "提交失败: %v", err)
		return
	}
	d, err := queryDishByID(id)
	if err != nil {
		writeErr(w, 500, "读取结果失败: %v", err)
		return
	}
	writeOK(w, d)
}

func handleUpdateDishStatus(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, 400, "无效 id")
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if err := decodeJSON(r, &in); err != nil || !validDishStatus(in.Status) {
		writeErr(w, 400, "状态只能是 want 或 done")
		return
	}
	var doneAt any
	if in.Status == dishDone {
		doneAt = nowText()
	}
	res, err := db.Exec(`UPDATE dish_wishes SET status = ?, done_at = ?, updated_at = ? WHERE id = ?`,
		in.Status, doneAt, nowText(), id)
	if err != nil {
		writeErr(w, 500, "更新失败: %v", err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeErr(w, 404, "菜品不存在")
		return
	}
	d, err := queryDishByID(id)
	if err != nil {
		writeErr(w, 500, "读取结果失败: %v", err)
		return
	}
	writeOK(w, d)
}

func handleDeleteDish(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeErr(w, 400, "无效 id")
		return
	}
	tx, err := db.Begin()
	if err != nil {
		writeErr(w, 500, "事务失败: %v", err)
		return
	}
	defer tx.Rollback()

	var imageID sql.NullInt64
	if err := tx.QueryRow(`SELECT image_id FROM dish_wishes WHERE id = ?`, id).Scan(&imageID); err != nil {
		if err == sql.ErrNoRows {
			writeErr(w, 404, "菜品不存在")
		} else {
			writeErr(w, 500, "查询失败: %v", err)
		}
		return
	}
	if _, err := tx.Exec(`DELETE FROM dish_wishes WHERE id = ?`, id); err != nil {
		writeErr(w, 500, "删除失败: %v", err)
		return
	}
	if imageID.Valid {
		var used int
		if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM entries WHERE screenshot_id = ?)
			+ (SELECT COUNT(*) FROM dish_wishes WHERE image_id = ?)`, imageID.Int64, imageID.Int64).Scan(&used); err != nil {
			writeErr(w, 500, "检查图片引用失败: %v", err)
			return
		}
		if used == 0 {
			if _, err := tx.Exec(`DELETE FROM screenshots WHERE id = ?`, imageID.Int64); err != nil {
				writeErr(w, 500, "删除图片失败: %v", err)
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, "提交失败: %v", err)
		return
	}
	writeOK(w, map[string]any{"id": id})
}
