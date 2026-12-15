# 交互终端

```bash
dbh connect local
```

```text
local/main> CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT);
OK
local/main> INSERT INTO users (name) VALUES ('Alice');
OK
local/main> \refresh
local/main> SELECT *
...> FROM users;
┌────┬───────┐
│ id │ name  │
├────┼───────┤
│ 1  │ Alice │
└────┴───────┘
(1 rows)
local/main> \q
```

- 提示符显示 `连接名/当前数据库>`（SQLite 为 `main`），切库成功后立即更新，失败时保留原目标；存在未提交事务时显示 `[TX]`（退出时提示未提交事务），开启 `\o FILE` 输出重定向时显示 `[>文件名]`；使用简洁彩色提示符，保留普通终端滚动记录；设置 `NO_COLOR=1` 可关闭提示符颜色。
- SQL 以 `;` 结束；未完成时按 Enter 继续换行，所有行仍可编辑。Alt-Enter 可直接插入换行。字符串、注释、PostgreSQL dollar quote 内的分号不会切分语句。续行提示符会根据未闭合词法状态显示 `'>`、`"> `、`` `> ``、`/*>`、`$$>` 或 `...>`。
- 在支持括号粘贴的终端中，多行粘贴保留换行、缩进和中文，整块留在输入区，按 Enter 后才执行；LF、CRLF 和 CR 换行均支持。粘贴中有多条 SQL 时，确认后按顺序执行。
- 输入过程中自动显示 SQL 关键字、表名、列名和终端命令的候选，无需先按 Tab；候选按不区分大小写的包含匹配过滤，前缀匹配优先，例如 `\describe pl` 可匹配 `platform`、`apple` 和 `sample`。`\use ` 之后只提示数据库名，`\describe `、`\indexes `、`\ddl ` 之后只提示表名，敲完空格即列出全部名称；`\i` / `\o` 提示本地文件路径，`\explain ` 支持 `analyze` 与 SQL 补全，`\run` / `\snippet run` 支持补全模板变量 `key=`。`\format ` 提示 `table`、`csv`、`json`、`tsv`；SQL 字符串和注释内不显示候选，退出字符串或注释后恢复。候选超过半屏时只显示一部分并提示剩余行数，移动选择时菜单随之滚动。Tab 或 ↓（候选显示时）进入候选菜单，方向键在菜单中移动，Enter 只确认候选、不执行，再按 Enter 才提交；Shift-Tab 选择上一项。结构来自当前数据库，不调用大模型。执行 `CREATE`/`ALTER`/`DROP`/`RENAME` 等 DDL 后会自动刷新表与字段缓存，也可手动执行 `\refresh` 更新候选项。`FROM`、`JOIN`、`UPDATE`、`INTO`、`TRUNCATE`、`ALTER/DROP TABLE [IF EXISTS]` 及同一 `FROM` 列表的逗号后只提示表；`FROM users u` 或 `FROM users AS u` 后输入 `u.` 可提示该表字段，无别名引用表时优先提示当前语句涉及表的字段；`ORDER`/`GROUP`/`PARTITION`、`LEFT/RIGHT/INNER/FULL/CROSS`、`IS [NOT]` 与 `ORDER BY <expr>` 后会提示对应续写关键词（如 `BY`、`JOIN`、`ASC`/`DESC`、`NULLS FIRST/LAST`）。这些候选来自缓存，按键时不查询数据库；暂不推导 CTE、子查询结果和表达式的字段。
- ↑/↓ 在多行输入中移动，到顶部/底部后回顾历史（在最后一行且有候选显示时，↓ 进入候选菜单）；Ctrl-R 打开模糊历史搜索面板（支持 `Ctrl-W` 删词、`Ctrl-D` 删除当前历史条目），在底部预览完整多行 SQL，按 Enter 回填到输入行（不立即执行），按 Esc 或 Ctrl-C 取消。匹配的历史 SQL 也会作为灰色文字预览，在输入末尾按 → 接受。Ctrl-C 在输入时清除整块输入，在查询或元命令执行期间取消当前操作并返回提示符；在空输入区按 Ctrl-D 退出。
- `\database [PATTERN]` 在 MySQL/PostgreSQL/MongoDB/ClickHouse/Redis 中列出数据库（支持按不区分大小写的子串或 `*`/`?` 通配符过滤），每行一个名称，与 `\tables` 一样不受 `\format` 影响。MySQL 使用 `SHOW DATABASES`，PostgreSQL 查询 `pg_database`，MongoDB 列出服务器数据库；列表范围由数据库权限决定。SQLite 不支持此命令。
- `\use DATABASE` 或 `USE DATABASE;` 切换当前数据库，成功后刷新表/集合和字段提示，不修改保存的连接配置。MySQL 保留当前会话；PostgreSQL 重新建立连接，临时表、会话设置和未提交事务不保留，连接失败时仍保留旧连接；MongoDB 复用客户端并选择数据库，新库在写入数据后出现。SQLite 不支持切库。
- `\tables [PATTERN]` 列出表和视图（支持按不区分大小写的子串或 `*`/`?` 通配符过滤）；`\describe TABLE` 显示每个字段的名称、类型、是否可空、默认值、主键顺序和注释，并附上索引列表；`\indexes TABLE` 单独查看索引；`\ddl TABLE` 输出表或视图的 `CREATE` DDL 语句（输入 `\ddl ` 时自动补全表名）。支持 `schema.table` 和带引号的名称（如 `"a.b"`、`"order items"`），可直接使用 `\tables` 列出的名称；SQLite 表名不区分大小写。结果遵循当前 `\format`（`\ddl` 始终输出原始 SQL）。
- 索引显示名称、唯一性、主键标记及索引字段/定义。MySQL 联合索引按字段顺序逐行显示，包含索引类型、前缀长度和排序方向。SQLite 没有原生字段注释，注释显示为 `NULL`；`INTEGER PRIMARY KEY` 使用 rowid 时没有独立索引，因此不会出现在索引列表中。CSV/JSON 下字段与索引结果顺序输出，不插入文本标题。
- `\history [PATTERN]` 查看或按关键字/通配符过滤历史，`\clear` 清除待执行 SQL，`\format [table|csv|json|tsv]` 查看或切换格式，`\limit [N|off]` 查看或调整单次查询最大返回行数（交互模式默认 `1000`，`off`/`0` 为不限），`\timeout [DUR]` 查看或调整单次查询超时（如 `30s`、`5m`），`\reconnect` 断线重连并恢复当前库，`\o [FILE]` / `\out [FILE]` 重定向输出到文件（无参数恢复终端），`\i FILE` / `\source FILE` 执行本地脚本文件，`\e` / `\edit` 调起 `$EDITOR` 编辑查询，`\watch [SEC]` 按间隔重复执行上一条查询（`Ctrl-C` 停止），`\explain [analyze] SQL` 查看执行计划，`\pager auto|on|off` 控制结果集交互分页浏览（默认 `auto`，在支持的交互终端上优先打开带固定表头、`No` 序号列与 `▸` 行选择标记的交互列表；非 TTY、`TERM=dumb`、`\o FILE` 输出重定向或超过 5000 行时自动回退为静态表格；结果包含 JSON 对象或数组时可在详情中打开[JSON 浏览器](#json-浏览器)；列表支持 `↑↓`/`jk` 选行、`←→` 横向滚动、`Tab`/`Shift-Tab`/`0`/`$`/`H`/`L` 横向跳列、`o`/`O` 按列客户端排序、`Enter`/`v` 打开选中行的单行详情（支持 `p` 切换 JSON 格式化、`Tab`/`[`/`]` 选字段、`c` 复制单字段、`y` 复制整行）、`&` 行过滤、`s` 导出、`y` 复制选中行、`/` 搜索并用 `n`/`N` 跳转、`?` 查看快捷键帮助及 `Esc` 清空/返回），`\truncate [N|off]` 查看或调整单元格显示截断宽度（`table` 默认 `200` 字符，大 BLOB 与高维向量显示摘要；`off`/`0` 查看完整内容），`\run NAME [key=value ...]` / `\snippet [list|show|save|run|rm]` 管理并执行模板化 Snippet（支持 `{{key}}` 变量替换、名补全与变量名补全），`\help` 查看帮助；未知元命令会给出最相近的命令建议。
- 在查询结果表格上用鼠标拖选文字，再按终端的复制快捷键，例如 Linux 上的 `Ctrl-Shift-C` 或 macOS 上的 `⌘C`。分页时也能直接拖选。终端支持备用屏幕滚动时，可以在分页器里使用鼠标滚轮。
- 交互输入行支持 SQL 实时语法高亮（关键字、字符串、注释、数字与元命令区分颜色，设置 `NO_COLOR=1` 自动关闭）。
- 慢查询或 `dbh erd pull` 执行期间，若 stderr 为交互终端且耗时超过 120ms，会在行内显示动态进度 Spinner 与实时耗时，完成后自动清行再输出结果，不污染 stdout 或脚本管道。

## JSON 浏览器

在交互终端使用 `\format table` 和默认的 `\pager auto`。查询结果先显示表格，Redis 的 `GET user:123` 只返回一个 JSON 值时也一样。分页器保留完整的 JSON 对象和数组，无需设置 `\truncate off`。`\pager off` 关闭交互浏览。

| 视图 | 操作 |
|---|---|
| 表格 | JSON 显示字段数或元素数。`↑` `↓` 选行，`Enter` 打开行详情 |
| 行详情 | `↑` `↓` 或 `Tab` 选字段，`Enter` 独立折叠或展开，`v` 查看选中字段的 JSON 树 |
| JSON 树 | `↑` `↓` 移动，`Space` 或 `Enter` 展开或收起当前节点 |

行详情中用 `←` `→` 切换行，`j` `k` 滚动。树视图中用 `←` 收起、`→` 展开，`E` 全部展开，`C` 全部收起。`p` 切换原文，`c` 复制当前节点的 JSON 值，`y` 复制整行。`Esc` 返回上层，`q` 退出分页器。

## 历史

历史按连接名存储，保留多行 SQL，默认保留最近 1000 条；重复 SQL 移至最新位置。全局 `--history-limit N` 调整保留条数，`0` 为不限，适用于启动读取、记录和当前交互会话。写入历史使用文件锁和原子替换。

```bash
dbh history local --search users    # 不区分大小写的文本搜索
dbh history local --clear           # 清空该连接的历史
dbh connect local --history-limit 200
```

`--no-history` 禁用本次历史读取与记录。交互执行后默认在 stderr 显示耗时与行数统计。

## 限制

支持常规 SQL、PostgreSQL dollar quote 块、`DELIMITER <token>` 客户端指令，以及 `CREATE [TEMP|OR REPLACE] TRIGGER|PROCEDURE|FUNCTION ... BEGIN ... END;` 复合语句内部分句。

MongoDB、Redis 的交互差异见 [各数据库说明](drivers.md)。
