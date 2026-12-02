package main

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 导出接口：把各业务表导成 UTF-8 BOM 的 CSV（Excel 双击中文不乱码）。
// 走现有 authGate 鉴权，不新增任何令牌；只读，不改数据库。
//
//   GET /api/export/csv            → zip 打包全部表
//   GET /api/export/csv?table=xxx  → 单表 CSV
//   GET /api/export/tables         → 可导出的表清单（JSON）

type exportTable struct {
	Key    string `json:"key"`
	File   string `json:"file"`
	Title  string `json:"title"`
	Header []string
	Build  func() ([][]string, error)
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case []byte:
		i, err := strconv.ParseInt(string(n), 10, 64)
		return i, err == nil
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		return i, err == nil
	}
	return 0, false
}

func txt(v any) string {
	if v == nil {
		return ""
	}
	switch s := v.(type) {
	case []byte:
		return string(s)
	case time.Time:
		return s.Format(time.RFC3339)
	case string:
		return s
	default:
		return fmt.Sprint(v)
	}
}

// queryCSV 执行只读查询，用给定中文表头，把每行按列顺序转成字符串。
func queryCSV(header []string, q string, args ...any) ([][]string, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := [][]string{header}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		line := make([]string, len(cols))
		for i := range cols {
			line[i] = txt(vals[i])
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

// nameMap 读取 id→name 映射，用于把流水里的外键换成可读名称。
func nameMap(q string) map[int64]string {
	m := map[int64]string{}
	rows, err := db.Query(q)
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err == nil {
			m[id] = name
		}
	}
	return m
}

// entryTagsMap 读取每条流水的标签名（顿号连接）。
func entryTagsMap() map[int64]string {
	m := map[int64]string{}
	rows, err := db.Query(`SELECT et.entry_id, t.name FROM entry_tags et JOIN tags t ON t.id = et.tag_id`)
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var eid int64
		var name string
		if err := rows.Scan(&eid, &name); err == nil {
			if m[eid] != "" {
				m[eid] += "、"
			}
			m[eid] += name
		}
	}
	return m
}

func exportEntries() ([][]string, error) {
	members := nameMap(`SELECT id, name FROM members`)
	cats := nameMap(`SELECT id, name FROM categories`)
	allocs := nameMap(`SELECT id, name FROM allocations`)
	tags := entryTagsMap()
	typeCN := map[string]string{"income": "收入", "expense": "支出"}
	sourceCN := map[string]string{"screenshot": "账单识别", "manual": "手工"}

	rows, err := db.Query(`SELECT id, type, amount_cents, occurred_at, member_id, category_id,
		allocation_id, source, COALESCE(note,''), created_at FROM entries ORDER BY occurred_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{{"ID", "类型", "金额(元)", "发生时间", "成员", "分类", "预算", "标签", "来源", "备注", "创建时间"}}
	for rows.Next() {
		var id int64
		var typ, at, source, note, created string
		var cents int64
		var mid, cid, aid any
		if err := rows.Scan(&id, &typ, &cents, &at, &mid, &cid, &aid, &source, &note, &created); err != nil {
			return nil, err
		}
		midi, _ := toInt64(mid)
		cidi, _ := toInt64(cid)
		aidi, _ := toInt64(aid)
		out = append(out, []string{
			strconv.FormatInt(id, 10),
			pickCN(typeCN, typ),
			fmt.Sprintf("%.2f", float64(cents)/100),
			at, members[midi], cats[cidi], allocs[aidi], tags[id],
			pickCN(sourceCN, source), note, created,
		})
	}
	return out, rows.Err()
}

func pickCN(m map[string]string, k string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return k
}

func exportAllocations() ([][]string, error) {
	cats := nameMap(`SELECT id, name FROM categories`)
	batchCN := map[string]string{"first": "月初", "mid": "月中"}
	rows, err := db.Query(`SELECT id, period, batch, name, category_id, budget_cents,
		COALESCE(note,''), created_at FROM allocations ORDER BY period, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{{"ID", "周期", "批次", "名称", "分类", "预算金额(元)", "备注", "创建时间"}}
	for rows.Next() {
		var id int64
		var period, batch, name, note, created string
		var cid any
		var cents int64
		if err := rows.Scan(&id, &period, &batch, &name, &cid, &cents, &note, &created); err != nil {
			return nil, err
		}
		cidi, _ := toInt64(cid)
		out = append(out, []string{
			strconv.FormatInt(id, 10), period, pickCN(batchCN, batch), name, cats[cidi],
			fmt.Sprintf("%.2f", float64(cents)/100), note, created,
		})
	}
	return out, rows.Err()
}

func exportPlans() ([][]string, error) {
	rows, err := db.Query(`SELECT id, name, period, COALESCE(note,''), status, created_at,
		COALESCE(completed_at,'') FROM plans ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	statusCN := map[string]string{"active": "进行中", "completed": "已完成"}
	out := [][]string{{"ID", "名称", "周期", "备注", "状态", "创建时间", "完成时间"}}
	for rows.Next() {
		var id int64
		var name, period, note, status, created, completed string
		if err := rows.Scan(&id, &name, &period, &note, &status, &created, &completed); err != nil {
			return nil, err
		}
		out = append(out, []string{strconv.FormatInt(id, 10), name, period, note, pickCN(statusCN, status), created, completed})
	}
	return out, rows.Err()
}

func exportPlanAllocations() ([][]string, error) {
	plans := nameMap(`SELECT id, name FROM plans`)
	allocs := nameMap(`SELECT id, name FROM allocations`)
	rows, err := db.Query(`SELECT plan_id, allocation_id FROM plan_allocations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{{"计划单", "预算"}}
	for rows.Next() {
		var pid, aid int64
		if err := rows.Scan(&pid, &aid); err != nil {
			return nil, err
		}
		out = append(out, []string{plans[pid], allocs[aid]})
	}
	return out, rows.Err()
}

func exportStockItems() ([][]string, error) {
	stockCats := map[string]string{}
	rows, err := db.Query(`SELECT key, name FROM stock_categories`)
	if err == nil {
		for rows.Next() {
			var k, n string
			if err := rows.Scan(&k, &n); err == nil {
				stockCats[k] = n
			}
		}
		rows.Close()
	}

	rows, err = db.Query(`SELECT id, name, category_key, COALESCE(category_name,''), COALESCE(unit,''),
		qty, amount_cents, COALESCE(expiry_date,''), status, COALESCE(CAST(entry_id AS TEXT),''),
		auto_created, COALESCE(note,''), created_at FROM stock_items ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{{"ID", "名称", "品类key", "品类", "单位", "数量", "金额(元)", "保质期至", "状态", "来源流水ID", "创建方式", "备注", "创建时间"}}
	for rows.Next() {
		var id int64
		var name, key, catName, unit, expiry, status, entryID, note, created string
		var qty any
		var cents int64
		var auto int
		if err := rows.Scan(&id, &name, &key, &catName, &unit, &qty, &cents, &expiry,
			&status, &entryID, &auto, &note, &created); err != nil {
			return nil, err
		}
		cat := stockCats[key]
		if cat == "" {
			cat = catName
		}
		autoTxt := "手工"
		if auto != 0 {
			autoTxt = "自动"
		}
		out = append(out, []string{
			strconv.FormatInt(id, 10), name, key, cat, unit,
			strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", toFloat(qty)), "0"), "."),
			fmt.Sprintf("%.2f", float64(cents)/100), expiry, status, entryID, autoTxt, note, created,
		})
	}
	return out, rows.Err()
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case []byte:
		f, _ := strconv.ParseFloat(string(n), 64)
		return f
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}

func exportStockMovements() ([][]string, error) {
	items := nameMap(`SELECT id, name FROM stock_items`)
	kindCN := map[string]string{"in": "入库", "consume": "消耗", "waste": "损耗"}
	rows, err := db.Query(`SELECT id, item_id, kind, qty, COALESCE(note,''), created_at FROM stock_movements ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{{"ID", "物品ID", "物品名称", "类型", "数量", "备注", "时间"}}
	for rows.Next() {
		var id, itemID int64
		var kind, note, created string
		var qty any
		if err := rows.Scan(&id, &itemID, &kind, &qty, &note, &created); err != nil {
			return nil, err
		}
		out = append(out, []string{
			strconv.FormatInt(id, 10), strconv.FormatInt(itemID, 10), items[itemID], pickCN(kindCN, kind),
			strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", toFloat(qty)), "0"), "."), note, created,
		})
	}
	return out, rows.Err()
}

func exportDishes() ([][]string, error) {
	members := nameMap(`SELECT id, name FROM members`)
	rows, err := db.Query(`SELECT id, title, COALESCE(note,''), COALESCE(CAST(image_id AS TEXT),''),
		member_id, status, created_at, updated_at, COALESCE(done_at,'') FROM dish_wishes ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{{"ID", "菜名", "备注", "图片ID", "点菜人", "状态", "创建时间", "更新时间", "完成时间"}}
	for rows.Next() {
		var id int64
		var title, note, imageID, status, created, updated, done string
		var mid any
		if err := rows.Scan(&id, &title, &note, &imageID, &mid, &status, &created, &updated, &done); err != nil {
			return nil, err
		}
		midi, _ := toInt64(mid)
		out = append(out, []string{
			strconv.FormatInt(id, 10), title, note, imageID, members[midi], status, created, updated, done,
		})
	}
	return out, rows.Err()
}

func exportTables() []exportTable {
	return []exportTable{
		{"entries", "流水.csv", "流水", nil, exportEntries},
		{"allocations", "预算.csv", "预算", nil, exportAllocations},
		{"plans", "计划单.csv", "计划单", nil, exportPlans},
		{"plan_allocations", "计划单-预算关联.csv", "计划单-预算关联", nil, exportPlanAllocations},
		{"stock_items", "库存物品.csv", "库存物品", nil, exportStockItems},
		{"stock_movements", "库存变动.csv", "库存变动", nil, exportStockMovements},
		{"dishes", "点菜.csv", "点菜", nil, exportDishes},
		{"members", "成员.csv", "成员", nil, func() ([][]string, error) {
			return queryCSV([]string{"ID", "姓名", "创建时间"}, `SELECT id, name, created_at FROM members ORDER BY id`)
		}},
		{"categories", "分类.csv", "分类", nil, func() ([][]string, error) {
			return queryCSV([]string{"ID", "父ID", "名称", "类型", "排序"}, `SELECT id, parent_id, name, kind, sort_order FROM categories ORDER BY id`)
		}},
		{"tags", "标签.csv", "标签", nil, func() ([][]string, error) {
			return queryCSV([]string{"ID", "名称"}, `SELECT id, name FROM tags ORDER BY id`)
		}},
		{"stock_categories", "库存品类.csv", "库存品类", nil, func() ([][]string, error) {
			return queryCSV([]string{"ID", "key", "名称", "关键词", "保质期(天)", "排序", "内置", "创建时间"},
				`SELECT id, key, name, keywords, shelf_days, sort_order, is_builtin, created_at FROM stock_categories ORDER BY id`)
		}},
		{"screenshots", "截图清单.csv", "截图清单", nil, func() ([][]string, error) {
			return queryCSV([]string{"ID", "文件名", "MIME", "大小(字节)", "状态", "备注", "上传时间"},
				`SELECT id, filename, mime, size, status, COALESCE(note,''), uploaded_at FROM screenshots ORDER BY id`)
		}},
	}
}

// csvBytes 生成带 BOM 的 CSV 字节，Excel 直接打开不乱码。
func csvBytes(rows [][]string) ([]byte, error) {
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	w := csv.NewWriter(&buf)
	for _, row := range rows {
		// 防止 CSV 注入：以 = + - @ 开头的单元格前加单引号
		for i := range row {
			if strings.HasPrefix(row[i], "=") || strings.HasPrefix(row[i], "+") ||
				strings.HasPrefix(row[i], "-") || strings.HasPrefix(row[i], "@") {
				row[i] = "'" + row[i]
			}
		}
		if err := w.Write(row); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

func handleExportTables(w http.ResponseWriter, r *http.Request) {
	list := []map[string]string{}
	for _, t := range exportTables() {
		list = append(list, map[string]string{"key": t.Key, "file": t.File, "title": t.Title})
	}
	writeOK(w, list)
}

func handleExportCSV(w http.ResponseWriter, r *http.Request) {
	table := r.URL.Query().Get("table")
	all := exportTables()

	if table == "" || table == "all" {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		stamp := time.Now().Format("2006-01-02")
		for _, t := range all {
			rows, err := t.Build()
			if err != nil {
				writeErr(w, 500, "导出 %s 失败: %v", t.Title, err)
				return
			}
			data, err := csvBytes(rows)
			if err != nil {
				writeErr(w, 500, "生成 %s 失败: %v", t.Title, err)
				return
			}
			f, err := zw.Create("财务数据_" + stamp + "/" + t.File)
			if err != nil {
				writeErr(w, 500, "打包失败: %v", err)
				return
			}
			if _, err := f.Write(data); err != nil {
				writeErr(w, 500, "打包失败: %v", err)
				return
			}
		}
		if err := zw.Close(); err != nil {
			writeErr(w, 500, "打包失败: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="finance-export-`+stamp+`.zip"`)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(buf.Bytes())
		return
	}

	for _, t := range all {
		if t.Key != table {
			continue
		}
		rows, err := t.Build()
		if err != nil {
			writeErr(w, 500, "导出 %s 失败: %v", t.Title, err)
			return
		}
		data, err := csvBytes(rows)
		if err != nil {
			writeErr(w, 500, "生成 %s 失败: %v", t.Title, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlPathEscape(t.File))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
		return
	}
	writeErr(w, 404, "未知数据表: %s", table)
}

func urlPathEscape(s string) string {
	// 只用于 Content-Disposition 的文件名，逐字节百分号编码非 ASCII 与空格。
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
