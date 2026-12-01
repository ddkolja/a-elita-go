#!/usr/bin/env python3
"""Дословно выносит HTML-константы легаси (app/web_ui.py) в web/*.html через ast.
Ничего не правит: только читает. Запуск: python3 scripts/extract_pages.py ../prod-source/app/web_ui.py"""
import ast, sys, pathlib

src, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2] if len(sys.argv) > 2 else "web")
tree = ast.parse(src.read_text(encoding="utf-8"))
want = {"LOGIN_PAGE": "login.html"}  # signup остаётся в Python (кука "signup" там не выставляется — маршрут мёртв)
for node in tree.body:
    if isinstance(node, ast.Assign) and isinstance(node.value, ast.Constant) \
            and isinstance(node.value.value, str):
        for t in node.targets:
            if isinstance(t, ast.Name) and t.id in want:
                p = out / want[t.id]
                p.write_text(node.value.value, encoding="utf-8")
                print(f"{t.id} -> {p} ({p.stat().st_size} bytes)")
