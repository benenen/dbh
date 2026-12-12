# 性能与回归审计

基线为 `2a6868a`。当前分支截至该提交共有 107 个提交，其中 20 个标题以 `fix` 开头。下表逐项列出可执行检查的范围。合并在功能提交中的修复、未提交的问题、外部缺陷系统和依赖内部的全部行为没有穷举。

## 复测

在基线和修改版使用相同的 Go 版本、机器和基准文件。基线需要复制新版的 `internal/erd/path_property_test.go` 和 `internal/dbh/filter_property_test.go`。以下命令中的空测试正则让基线能单独运行基准。常规测试仍须另跑。

```sh
go test ./internal/erd ./internal/dbh -run '^$' -bench 'PathChain|WildcardSuffix' -benchmem -benchtime=200ms -count=3
go test ./...
go vet ./...
golangci-lint run
make e2e
```

`BenchmarkPathChain` 计时包含建邻接表、搜索与重建，不含读取 DBML 和启动 CLI。旧实现对长度为 d 的路径反复在切片头插入，用于复制旧元素的次数之和为 d(d−1)/2。现在每一步只写一个槽，生成结果时复制 d 个元素。图的构造和排序成本仍在。

`BenchmarkWildcardSuffix` 模拟 16 KiB 重复字符与一个在最后一字节失配的长后缀。它刻意放大回溯开销，未计入输入的小写转换、读库和输出成本。

Go 1.27.1、Linux amd64、i5-1340P 上的三轮中位数如下。每轮基线 5,000 跳仅完成一次迭代，耗时受机器负载影响。每次分配量为累计分配字节，不代表峰值内存。

| 场景 | 基线 | 修改后 | 提速 |
|---|---:|---:|---:|
| 10 跳 | 10.43 µs | 6.23 µs | 1.7 倍 |
| 100 跳 | 250.13 µs | 80.79 µs | 3.1 倍 |
| 1,000 跳 | 23.56 ms | 1.14 ms | 20.6 倍 |
| 5,000 跳 | 929.85 ms | 7.98 ms | 116.5 倍 |
| 通配符长后缀失配 | 5.17 ms | 104.5 ns | 约 4.95 万倍 |

5,000 跳每次分配量从约 1,123 MB 降到 3.92 MB。上述数字只适用于指定输入与函数，不能外推至整个 CLI 或数据库执行时间。

## 不变量和证明范围

以下为算法上的手工证明。假设内存充足、长度和距离可用 Go 的 int 表示、调用期间输入不被修改。有限枚举用来核对实现，不提供全仓库的机器验证。

### 最短路径

设 G 为按来源过滤后的有限无向多重图，每条边权为 1。起点 s 与终点 t 不同。记 δ(v) 为 s 到 v 的最小边数。要证 BFS 首次记录的 dist(v) = δ(v)。

1. 起点的距离为零。FIFO 队列按非降距离出队，因为处理距离 k 的顶点只在队尾加入距离 k+1 的顶点，且每个顶点至多入队一次。
2. 假设距离不超过 k 的顶点都已正确标记。处理第 k 层时，新发现的 v 有长度 k+1 的路径。若存在更短路径，其倒数第二个顶点距离小于 k，已经处理并发现 v，矛盾。反过来，每个最短距离为 k+1 的顶点都有一个第 k 层前驱，处理完这一层必被发现。归纳成立。
3. 发现 t 后仍处理完整个前一层。所有最短前驱恰好满足 dist(u)+1 = dist(v)，包括平行边。沿前驱回溯，距离每步严格减一，恰好 δ(t) 步到达唯一距离为零的 s。任何最短路径的每个前缀也最短，否则可缩短整条路径。因此按前驱遍历能列出全部最短路径，达到上限时只返回遍历前缀。上限为一时，只保留首次到达的前驱与遍历第一条路径等价。
4. 回溯进入深度 k 时，缓冲区下标 k 到末尾已是当前节点通往 t 的后缀。沿前驱只写 k−1，归纳到零即得完整路径。复制切片后，兄弟分支不会覆写已返回的步骤。

`TestShortestPathsExhaustive` 枚举固定端点的四顶点简单图。六条候选边各有缺失、推断、声明三种状态，两种来源过滤共 1,458 组。独立答案来自五条可能的简单路径。平行边另由 `TestAllPathsAndParallelEdges` 和 `TestCompositePairIdentity` 检查。

### 字符串和结果列

- **后缀消去**。对合法 UTF-8 输入，令 L 为不含通配符的末尾字面量，则匹配 P·L 的字符串集合恰为 {x·L | x 匹配 P}。正向由最后 |L| 个字符只能逐个匹配得到，反向由拼接得到。因此可先剥离 L。旧实现还把值中的星号优先当成相同字面量，导致值 `*` 与模式 `*?` 不匹配。此时星号应匹配空串。新实现按模式符号优先，`TestWildcardLanguage` 对字母表 `*?a界` 上长度 0 到 4 的 341² 对输入与递归定义逐一比对。
- **键名往返**。对合法 UTF-8 键 k，SplitTokens(QuoteToken(k)) 恰含 k 一个元素。非空且无引号和空白的键按原文读取。否则外层双引号先开启一个参数，空串也成立。每个反斜杠和双引号前增加一个反斜杠，解析时这两个字符恰输出原字符并结束转义，其他字符原样输出。按字符归纳，末尾引号总能关闭参数。旧实现对带空格和反斜杠的键 `a b\c` 会丢失反斜杠。
- **别名唯一**。对合法 UTF-8 列名，首个同名列使用原名。其余列从 2 开始单调递增地寻找后缀，并跳过全部原名。若两个生成名相同，按最后一个下划线拆分，必有相同前缀和相同后缀数字，违反同一前缀下后缀严格递增的约束。保留名有限，因此搜索终止。由 `FuzzObjectKeepsEveryAlias` 与独立分配逻辑比对。
- **复合键配对**。对于两端等长且至少两列的关系，对每一对列编码再排序。任意同步排列都只改变排序前的次序，交换端点仅交换两个方向的编码，取较小者不变。旧算法分别排序，会把 (a,b) 对 (x,y) 与 (a,b) 对 (y,x) 合并。此证明不涉及不同关系操作符、列数不一致的输入或关系名称。

### 会话边界

- `TestPagerRowLimitProperty` 用模拟连接检查 0 到 8 行与上限 0 到 9 的组合，确认单结果集进入分页器前已关闭，行数与截断标记正确。多结果集在仍有下一组时需要保持连接，不能将这一结论推广到每一页。
- `TestWrappedDMLReplay` 给出旧行为的反例。带写操作的 WITH 可能允许刷新，EXPLAIN ANALYZE 包裹的 DELETE 可能允许断线重试。现在两条路径都会检查这些包装语句中的未引用写关键字。该规则可能保守地拒绝含同名关键字的只读语句。仅凭 SQL 文本不能证明用户函数无副作用，例如 SELECT 调用的函数可能写库。
- Redis 原游标在首次 Next 前取 Row 会访问下标 −1。共享游标现在返回错误。`TestReplyRowBounds` 和 `TestMemoryRowsBounds` 检查 0 到 16 行。etcd、bbolt、OpenObserve 读完后使当前行失效，普通缓冲游标保留末行。

## 修复提交与验证

| 提交 | 性质或回归检查 | 边界 |
|---|---|---|
| 4d48481 | TestOrderByPrefixProperty | 排序表达式、前项和方向前缀组合 |
| b91e5fb | TestPagerRowLimitProperty、TestWrappedDMLReplay、TestTerminalPagerF5Refresh | 模拟连接与 PTY，真实断线另测 |
| 68a793c | FuzzGeneratedDBMLNotesRoundTrip | 生成和重读表、字段注释 |
| ca73184 | TestTerminalLargeResultSetPager | PTY 检查模式切换与恢复，无法模拟所有终端的鼠标选择 |
| d6fef14 | TestSQLiteURLWithoutPathExplainsMemoryOption | 别名、大小写和空白组合，检查末尾标点 |
| d5dc1d0 | TestMilvusDatabasesFallbackOnlyForMissingEndpoint | HTTP 状态与库名组合 |
| e61ec45 | TestOpenObserveDriverOperations | 多种查询检查开始时间等于 1 且早于结束时间 |
| d33319b | Redis、Elasticsearch、InfluxDB、Milvus、OpenObserve 的驱动 e2e | 外部服务和 CI 环境，未转成通用性质 |
| ebbc855 | golangci-lint run | 静态检查，未定义运行时性质 |
| a6c120d | TestNetworkDiagnosticsForEveryPort | 端口 1 到 65535 与 HTTP 401 对照 |
| e22679f | TestERDDatabases 和 CI 启动检查 | 实例就绪和方言差异依赖外部环境 |
| b76d681 | TestParseConfigOverridesDatabase | DSN 类型与目标库名组合，未验证真实连接池重置 |
| 6e17e82 | TestHTTPErrorPrefix、TestMissingPoolErrorPrefix | HTTP 400 到 599 和缺失连接池分支 |
| afafc74 | FuzzGeneratedDBMLNotesRoundTrip、TestGenerateDBMLSpecialCasesRoundTrip、TestIntrospectSQLiteEdgeCases | 部分为固定样例，未覆盖所有方言的线上元数据 |
| f1c7113 | TestProjectRootSelectsNearestRealGitMarker | 三级目录的 64 种布局 |
| ad04ccb | FuzzQueryJSONPreservesHTML | HTML 字符与 JSON 解码 |
| 6250571 | TestTerminalLongCandidateListKeepsInputVisible | 150 张表、多个实时输入前缀 |
| b37d125 | FuzzObjectKeepsEveryAlias、FuzzSplitIdentifierPreservesQuotedParts | 重名列、引用标识符 |
| b112846 | FuzzSplitSQLPreservesLexicalUnits、FuzzQueryDispatchAfterNestedComments、TestSQLLexerModesAreExclusive | 有界词法组合和生成输入 |
| b4c910f | TestTerminalCursorReportDoesNotBlockInput、TestTerminalPromptAtBottomKeepsCursorAndInputAligned | 多种光标回报和起始行，不能证明任意调度下无死锁 |
