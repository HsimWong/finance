#!/usr/bin/env python3
"""把财务库导出成一组 CSV（UTF-8 BOM，Excel 可直接打开）。

用法：
    python scripts/export_csv.py                  # 导出到 data/exports/<今天>/
    python scripts/export_csv.py --out <目录>      # 指定输出目录
    python scripts/export_csv.py --db <db 路径>    # 指定库（默认 data/finance.db）

只读取，不修改数据库。金额统一从「分」转成「元」字符串。
"""
import argparse
import csv
import datetime as dt
import os
import sqlite3
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def yuan(cents):
    if cents is None:
        return ""
    return f"{cents / 100:.2f}"


def dump(conn, out_dir):
    def write(name, header, rows):
        rows = list(rows)
        path = os.path.join(out_dir, name)
        with open(path, "w", encoding="utf-8-sig", newline="") as f:
            w = csv.writer(f)
            w.writerow(header)
            w.writerows(rows)
        print(f"  {name}: {len(rows)} 行")

    # 名称映射
    members = dict(conn.execute("SELECT id, name FROM members"))
    cats = dict(conn.execute("SELECT id, name FROM categories"))
    allocs = dict(conn.execute("SELECT id, name FROM allocations"))
    tags = dict(conn.execute("SELECT id, name FROM tags"))
    stock_cats = dict(conn.execute("SELECT key, name FROM stock_categories"))

    # 流水：带关联名称与标签
    entry_tag_map = {}
    for eid, tid in conn.execute("SELECT entry_id, tag_id FROM entry_tags"):
        entry_tag_map.setdefault(eid, []).append(tags.get(tid, str(tid)))
    type_cn = {"income": "收入", "expense": "支出"}
    source_cn = {"screenshot": "账单识别", "manual": "手工"}
    rows = []
    for r in conn.execute(
        "SELECT id, type, amount_cents, occurred_at, member_id, category_id, "
        "allocation_id, source, note, created_at FROM entries ORDER BY occurred_at, id"
    ):
        eid, typ, cents, at, mid, cid, aid, src, note, created = r
        rows.append([
            eid, type_cn.get(typ, typ), yuan(cents), at,
            members.get(mid, ""), cats.get(cid, ""), allocs.get(aid, ""),
            "、".join(entry_tag_map.get(eid, [])), source_cn.get(src, src),
            note or "", created,
        ])
    write("流水.csv", ["ID", "类型", "金额(元)", "发生时间", "成员", "分类", "预算", "标签", "来源", "备注", "创建时间"], rows)

    # 预算
    batch_cn = {"first": "月初", "mid": "月中"}
    rows = [[
        r[0], r[1], batch_cn.get(r[2], r[2]), r[3], cats.get(r[4], ""),
        yuan(r[5]), r[6] or "", r[7],
    ] for r in conn.execute(
        "SELECT id, period, batch, name, category_id, budget_cents, note, created_at "
        "FROM allocations ORDER BY period, id"
    )]
    write("预算.csv", ["ID", "周期", "批次", "名称", "分类", "预算金额(元)", "备注", "创建时间"], rows)

    # 计划单 + 关联
    status_cn = {"active": "进行中", "completed": "已完成"}
    rows = [[r[0], r[1], r[2], r[3] or "", status_cn.get(r[4], r[4]), r[5], r[6] or ""]
            for r in conn.execute(
                "SELECT id, name, period, note, status, created_at, completed_at "
                "FROM plans ORDER BY id"
            )]
    write("计划单.csv", ["ID", "名称", "周期", "备注", "状态", "创建时间", "完成时间"], rows)
    plan_names = dict(conn.execute("SELECT id, name FROM plans"))
    rows = [[plan_names.get(p, p), allocs.get(a, a)] for p, a in
            conn.execute("SELECT plan_id, allocation_id FROM plan_allocations")]
    write("计划单-预算关联.csv", ["计划单", "预算"], rows)

    # 库存物品
    rows = [[
        r[0], r[1], r[2], stock_cats.get(r[2], r[3] or ""), r[4], r[5], yuan(r[6]),
        r[7] or "", r[8], r[9] or "", "自动" if r[10] else "手工", r[11] or "", r[12],
    ] for r in conn.execute(
        "SELECT id, name, category_key, category_name, unit, qty, amount_cents, "
        "expiry_date, status, entry_id, auto_created, note, created_at "
        "FROM stock_items ORDER BY id"
    )]
    write("库存物品.csv", ["ID", "名称", "品类key", "品类", "单位", "数量", "金额(元)", "保质期至", "状态", "来源流水ID", "创建方式", "备注", "创建时间"], rows)

    # 库存变动
    kind_cn = {"in": "入库", "consume": "消耗", "waste": "损耗"}
    item_names = dict(conn.execute("SELECT id, name FROM stock_items"))
    rows = [[r[0], r[1], item_names.get(r[1], ""), kind_cn.get(r[2], r[2]), r[3], r[4] or "", r[5]]
            for r in conn.execute(
                "SELECT id, item_id, kind, qty, note, created_at FROM stock_movements ORDER BY id"
            )]
    write("库存变动.csv", ["ID", "物品ID", "物品名称", "类型", "数量", "备注", "时间"], rows)

    # 点菜
    rows = [[r[0], r[1], r[2] or "", r[3] or "", members.get(r[4], ""), r[5], r[6], r[7], r[8] or ""]
            for r in conn.execute(
                "SELECT id, title, note, image_id, member_id, status, created_at, updated_at, done_at "
                "FROM dish_wishes ORDER BY id"
            )]
    write("点菜.csv", ["ID", "菜名", "备注", "图片ID", "点菜人", "状态", "创建时间", "更新时间", "完成时间"], rows)

    # 基础数据
    write("成员.csv", ["ID", "姓名", "创建时间"],
          conn.execute("SELECT id, name, created_at FROM members ORDER BY id"))
    write("分类.csv", ["ID", "父ID", "名称", "类型", "排序"],
          conn.execute("SELECT id, parent_id, name, kind, sort_order FROM categories ORDER BY id"))
    write("标签.csv", ["ID", "名称"],
          conn.execute("SELECT id, name FROM tags ORDER BY id"))
    write("库存品类.csv", ["ID", "key", "名称", "关键词", "保质期(天)", "排序", "内置", "创建时间"],
          conn.execute("SELECT id, key, name, keywords, shelf_days, sort_order, is_builtin, created_at FROM stock_categories ORDER BY id"))

    # 截图清单（不导图片二进制）
    write("截图清单.csv", ["ID", "文件名", "MIME", "大小(字节)", "状态", "备注", "上传时间"],
          conn.execute("SELECT id, filename, mime, size, status, note, uploaded_at FROM screenshots ORDER BY id"))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", default=os.path.join(ROOT, "data", "finance.db"))
    ap.add_argument("--out", default=None)
    args = ap.parse_args()
    if not os.path.exists(args.db):
        sys.exit(f"库不存在: {args.db}")
    out = args.out or os.path.join(ROOT, "data", "exports", dt.date.today().isoformat())
    os.makedirs(out, exist_ok=True)
    conn = sqlite3.connect(f"file:{args.db}?mode=ro", uri=True)
    try:
        dump(conn, out)
    finally:
        conn.close()
    print("导出完成:", out)


if __name__ == "__main__":
    main()
