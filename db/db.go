// Package db is the PostgreSQL data source for BLADE (取代旧 graph 单文件 SQLite)。
// 它打开连接、应用 schema、并 seed 内置 agent 与变量目录。
package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // pgx database/sql driver ("pgx")
	"github.com/lin9527ya/blade/config"
)

//go:embed schema.sql
var schemaSQL string

//go:embed blackboard.sql
var blackboardSQL string

const schemaMigrationLockKey int64 = 7337741001

// settingSchemaFingerprint 记录最近一次被应用的 schema.sql 指纹。「重启即迁移」意味着库的结构
// 由**最近一次启动的二进制**决定，事后想回答「这个库是哪一版结构」时，除了这份记录没有别的依据
// ——schema 里只有并发迁移用的 advisory lock，没有版本号。
const settingSchemaFingerprint = "schema_fingerprint"

// recordSchemaFingerprint 在迁移完成后把当前嵌入 schema.sql 的 sha256 写进 settings。
// **只有变了才写、才打日志**：正常重启（指纹没变）既不产生写也不产生噪音，而结构一变就有一行
// 「schema 已变更」——那正是排障时想知道的事。
// 失败只记一行日志：它只是可观测性，不该拦住启动。
func recordSchemaFingerprint(conn *sql.Conn) {
	ctx := context.Background()
	sum := sha256.Sum256([]byte(schemaSQL + blackboardSQL))
	want := hex.EncodeToString(sum[:])
	var prev string
	_ = conn.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=$1`, settingSchemaFingerprint).Scan(&prev)
	if prev == want {
		return
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ($1, $2)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, settingSchemaFingerprint, want); err != nil {
		log.Printf("[pg] schema 指纹落库失败（不影响启动）: %v", err)
		return
	}
	if prev == "" {
		log.Printf("[pg] schema 指纹已记录: %s", shortSum(want))
		return
	}
	log.Printf("[pg] schema 已变更: %s → %s（本次启动应用了新结构）", shortSum(prev), shortSum(want))
}

// shortSum 取指纹前 12 位用于日志；对异常短的存量值原样返回——那条路径跑在启动里，
// 一个手改过的 setting 不该让进程 panic。
func shortSum(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}

// maxOpenConns 是连接池上限，见 Open 里的说明。取值远低于 PostgreSQL 默认的
// max_connections=100，同时远高于应用自身的嵌套取连接深度（启动期的 schema
// advisory lock 会在持有一条连接的同时让 seedBuiltins 另取连接），不会自锁。
const maxOpenConns = 32

var schemaDeadlockRetryDelays = [...]time.Duration{
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
	time.Second,
}

type schemaExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func isPostgresDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func schemaBatch() string {
	fingerprint := sha256.Sum256([]byte(schemaSQL + blackboardSQL))
	want := hex.EncodeToString(fingerprint[:])
	return "SELECT set_config('blade.graph_migration','on',true);\n" + schemaSQL + "\n" + blackboardSQL +
		"\nUPDATE blackboard_versions SET epoch=md5(random()::text||clock_timestamp()::text) WHERE COALESCE((SELECT value FROM settings WHERE key='schema_fingerprint'),'') NOT IN ('','" + want + "');\nSELECT set_config('blade.graph_migration','off',true);"
}

func applySchemaWithRetry(ctx context.Context, execer schemaExecer, sleep func(time.Duration)) error {
	for attempt := 0; ; attempt++ {
		if _, err := execer.ExecContext(ctx, schemaBatch()); err != nil {
			if !isPostgresDeadlock(err) || attempt >= len(schemaDeadlockRetryDelays) {
				return err
			}
			sleep(schemaDeadlockRetryDelays[attempt])
			continue
		}
		return nil
	}
}

// withSchemaMigrationLock pins the session-level lock to one checked-out
// connection. Running pg_advisory_lock through *sql.DB is incorrect because a
// later schema or unlock call may use a different pooled PostgreSQL session.
func withSchemaMigrationLock(ctx context.Context, sqlDB *sql.DB, action func(*sql.Conn) error) (err error) {
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, schemaMigrationLockKey); err != nil {
		return fmt.Errorf("advisory lock: %w", err)
	}
	defer func() {
		if _, unlockErr := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, schemaMigrationLockKey); unlockErr != nil && err == nil {
			err = fmt.Errorf("advisory unlock: %w", unlockErr)
		}
	}()
	return action(conn)
}

// coordinateWithSchemaMigration makes long, multi-table archive transactions
// mutually exclusive with startup DDL while allowing ordinary runtime queries
// to continue normally.
func coordinateWithSchemaMigration(tx *sql.Tx) error {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, schemaMigrationLockKey); err != nil {
		return fmt.Errorf("coordinate with schema migration: %w", err)
	}
	return nil
}

// DSN resolves the PostgreSQL connection string and reports where it came from.
// Precedence: env BLADE_PG_DSN > config file (config.json). There is no
// built-in default — it errors if neither source is configured.
//
// Inside a test binary it additionally refuses the application database: tests
// create and delete tasks/findings, and TestMain historically issued
// `DELETE FROM llm_profiles`. Without this guard, running `go test` on a machine
// whose config.json points at the live database would mutate production data.
// Test databases must be isolated by name (contains "test"/"acceptance") or be
// named explicitly through BLADE_TEST_PG_DSN; BLADE_TEST_ALLOW_UNSAFE=1 is the
// deliberate escape hatch for unusual local setups.
func DSN() (dsn, source string, err error) {
	if !testing.Testing() {
		return config.PostgresDSN()
	}
	if v := strings.TrimSpace(os.Getenv("BLADE_TEST_PG_DSN")); v != "" {
		dsn, source = v, "环境变量 BLADE_TEST_PG_DSN"
	} else if dsn, source, err = config.PostgresDSN(); err != nil {
		return "", source, err
	}
	if err := guardTestDSN(dsn); err != nil {
		return "", source, err
	}
	return dsn, source, nil
}

// guardTestDSN rejects DSNs that would let a test mutate the configured
// application database or an unambiguously non-test database.
func guardTestDSN(dsn string) error {
	unsafe := strings.ToLower(strings.TrimSpace(os.Getenv("BLADE_TEST_ALLOW_UNSAFE")))
	if appDSN, ok := config.ConfigPostgresDSN(); ok && sameDatabase(dsn, appDSN) {
		return fmt.Errorf("拒绝在测试中连接应用数据库（%s）：测试会创建/删除数据。请设置 BLADE_TEST_PG_DSN 指向隔离测试库（如 blade_test）", databaseName(dsn))
	}
	if unsafe == "1" || unsafe == "true" || unsafe == "yes" {
		return nil
	}
	name := databaseName(dsn)
	if name == "" {
		return fmt.Errorf("测试 DSN 缺少数据库名：请设置 BLADE_TEST_PG_DSN 指向隔离测试库")
	}
	lower := strings.ToLower(name)
	if !strings.Contains(lower, "test") && !strings.Contains(lower, "acceptance") {
		return fmt.Errorf("拒绝在测试中使用非测试库 %q：请设置 BLADE_TEST_PG_DSN 指向名字含 test/acceptance 的隔离库（确需例外时显式设置 BLADE_TEST_ALLOW_UNSAFE=1）", name)
	}
	return nil
}

// IsTestDatabase reports whether dsn names an isolated test/acceptance database.
func IsTestDatabase(dsn string) bool {
	name := strings.ToLower(databaseName(dsn))
	return strings.Contains(name, "test") || strings.Contains(name, "acceptance")
}

// DatabaseNameForLog exposes only the database name (never the DSN/password) for
// diagnostic messages that must not leak credentials.
func DatabaseNameForLog(dsn string) string {
	name := databaseName(dsn)
	if name == "" {
		return "(unknown)"
	}
	return name
}

func databaseName(dsn string) string {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(u.Path, "/")
}

func sameDatabase(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Path == "" || ub.Path == "" {
		return false
	}
	hostA, hostB := ua.Hostname(), ub.Hostname()
	portA, portB := ua.Port(), ub.Port()
	if portA == "" {
		portA = "5432"
	}
	if portB == "" {
		portB = "5432"
	}
	return strings.EqualFold(hostA, hostB) && portA == portB && strings.TrimPrefix(ua.Path, "/") == strings.TrimPrefix(ub.Path, "/")
}

// DB wraps the shared *sql.DB. PG handles its own connection pool + concurrency
// (MVCC), so unlike the old SQLite store there is no process-wide write mutex.
type DB struct {
	*sql.DB
	readTx     *sql.Tx
	readCtx    context.Context
	queryCtx   context.Context // default for request-bound convenience reads
	authority  *WriteAuthority
	readErrors []error
	// lock 持有实例独占锁的那条连接（见 instance_lock.go）。
	lock instanceLock
}

// ensureDatabase connects to the postgres system database and creates the target
// database if it does not exist. dsn must be a postgres:// URL.
func ensureDatabase(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil // unparseable DSN — let the normal Open fail with a clear error
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	if dbName == "" || dbName == "postgres" {
		return nil
	}
	// connect to the postgres maintenance database instead
	adminDSN := *u
	adminDSN.Path = "/postgres"
	admin, err := sql.Open("pgx", adminDSN.String())
	if err != nil {
		return nil // best-effort; let Open surface the real error
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		return nil
	}
	var exists bool
	_ = admin.QueryRow(`SELECT true FROM pg_database WHERE datname=$1`, dbName).Scan(&exists)
	if !exists {
		if _, err := admin.Exec(`CREATE DATABASE ` + pgx.Identifier{dbName}.Sanitize()); err != nil {
			return fmt.Errorf("create database %q: %w", dbName, err)
		}
	}
	return nil
}

func configuredPGPoolLimits() (maxOpen, maxIdle int) {
	maxOpen = maxOpenConns
	if raw := strings.TrimSpace(os.Getenv("BLADE_PG_MAX_CONNS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n < 4 {
				n = 4
			}
			if n > 200 {
				n = 200
			}
			maxOpen = n
		}
	}
	maxIdle = maxOpen
	if raw := strings.TrimSpace(os.Getenv("BLADE_PG_MAX_IDLE_CONNS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n < 2 {
				n = 2
			}
			if n > maxOpen {
				n = maxOpen
			}
			maxIdle = n
		}
	}
	return maxOpen, maxIdle
}

// Open connects, applies the schema (idempotent), and seeds builtin rows.
func Open(dsn string) (*DB, error) { return openDatabase(dsn, false) }

func OpenRuntime(dsn string) (*DB, error) { return openDatabase(dsn, true) }

func openDatabase(dsn string, runtime bool) (*DB, error) {
	if err := ensureDatabase(dsn); err != nil {
		return nil, err
	}
	// 语句级超时兜底：全仓此前**没有任何** statement_timeout，一条卡住的查询会一直
	// 占着连接池里的一个连接，其余请求排队等待——现象是"所有接口一起变慢"，而且没有
	// 错误能把"慢"和"卡死"区分开。取 60s：最慢的常规路径（归档打包、存储体检的批量
	// 统计）都在秒级到十几秒，60s 只杀真正卡死的语句。
	//
	// 用 DSN 的 options 而不是启动时 SET 一次：后者只作用于当时那条连接，池里后来
	// 新建的连接不受影响，等于没有兜底。DSN 自己写了 statement_timeout 时以 DSN 为准。
	dsn = withStatementTimeout(dsn, defaultStatementTimeout)
	dsn = withSessionOption(dsn, "idle_in_transaction_session_timeout", defaultIdleInTxTimeout)
	dsn = withSessionOption(dsn, "lock_timeout", defaultLockTimeout)
	dsn = writerProtocolDSN(dsn)
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	// database/sql 默认不限制连接数：池里没有空闲连接时会无条件新建，一路顶到
	// PostgreSQL 的 max_connections（默认 100）才被拒，于是高峰期的查询拿到的是
	// `FATAL: sorry, too many clients already` 这种**错误**。封顶之后超额查询改为
	// 排队等待空闲连接——同样的负载下变成变慢而不是报错，调用方不必再去区分
	// "读不到"和"没有"。maxOpenConns 要留出余量给 psql / reset-password.sh 以及
	// 可能并存的其他实例；若 max_connections 调低过，这里也要跟着往下调。
	maxOpen, maxIdle := configuredPGPoolLimits()
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxIdle)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("ping postgres (%s): %w", config.Redact(dsn), err)
	}
	d := &DB{DB: sqlDB}
	if runtime {
		if err := d.AcquireInstanceLock(context.Background()); err != nil {
			sqlDB.Close()
			return nil, err
		}
	}
	// pgx runs multi-statement Exec via the simple protocol when there are no args.
	// Keep the dedicated lock connection checked out until both DDL and seeding
	// finish so concurrent application instances cannot initialize out of order.
	err = withSchemaMigrationLock(context.Background(), sqlDB, func(conn *sql.Conn) error {
		if err := applySchemaWithRetry(context.Background(), conn, time.Sleep); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
		if err := backfillOwnership(conn); err != nil {
			return fmt.Errorf("backfill ownership: %w", err)
		}
		if err := d.seedBuiltins(); err != nil {
			return fmt.Errorf("seed builtins: %w", err)
		}
		if err := repairGoalIntentLineage(context.Background(), conn); err != nil {
			return fmt.Errorf("repair intent lineage: %w", err)
		}
		// 记指纹（在同一把迁移锁内，且用同一个 checked-out 连接），让「这个库是哪一版结构」
		// 事后可查。见 recordSchemaFingerprint 的说明。
		recordSchemaFingerprint(conn)
		return nil
	})
	if err != nil {
		d.ReleaseInstanceLock()
		d.Close()
		return nil, err
	}
	return d, nil
}

// backfillOwnership marks pre-ownership prompt/tool-profile rows. It runs once,
// inside the schema migration lock and before the server seeds any prompt, so a
// system-saved prompt from an older release is recognized as managed (and can be
// upgraded) instead of being mistaken for a user customization forever.
func backfillOwnership(conn *sql.Conn) error {
	var done bool
	if err := conn.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM settings WHERE key='ownership_backfill_v1')`).Scan(&done); err != nil {
		return err
	}
	if done {
		return nil
	}
	// Existing prompts saved by the platform (not the UI) are managed bodies.
	if _, err := conn.ExecContext(context.Background(), `UPDATE agent_prompts SET origin='system' WHERE origin='user' AND updated_by='system'`); err != nil {
		return err
	}
	// Only planner's tool bindings are a code-owned profile today. Other agents
	// are intentionally user-customizable.
	if _, err := conn.ExecContext(context.Background(), `UPDATE agents SET tool_profile_origin='system' WHERE key='planner'`); err != nil {
		return err
	}
	_, err := conn.ExecContext(context.Background(), `INSERT INTO settings(key,value) VALUES ('ownership_backfill_v1','true') ON CONFLICT (key) DO NOTHING`)
	return err
}

// builtinAgent describes one of the fixed agents and its prompt-variable catalog.
type builtinAgent struct {
	key, name, role, desc string
	vars                  []promptVar
	interactiveShell      bool // 建行时的默认交互式 shell 开关；ON CONFLICT 不覆盖用户后续手动开关
	runSeconds            *int // 建行时的单次 run 墙钟上限(秒)；nil=用种子默认(1200)，0=不限时
}

type promptVar struct{ name, desc, example, source string }

// intp 返回 v 的指针，用于给 builtinAgent 可选字段(如 runSeconds)显式取值。
func intp(v int) *int { return &v }

// builtinAgents mirrors docs §5(a). 内置工具不入库；这里只 seed agent + 变量目录。
// 注：planner/worker/mainagent/auto 的交互式 shell 默认由下方 interactive_shell_default_v1
// 块统一置 true（尊重后续 toggle）；这里的 interactiveShell 只给需要「建行即默认开」的新 agent。
var builtinAgents = []builtinAgent{
	{"goals", "目标拆解", "goals", "把渗透任务目标拆解成若干独立、可验证的子目标。", []promptVar{
		{"EngagementDescription", "任务描述（测试对象/背景）", "测试 example.com 站点", "exploration"},
		// Now 是全局 runtime 变量(见 server.globalPromptVars),不再在各 agent 目录里
		// 重复定义,否则 withGlobalVars 追加时会与全局项撞名。
	}, false, nil},
	{"planner", "规划", "planner", "读取态势、判定目标，只在确有未覆盖的新方向时补充探索意图（每任务一个规划循环）。", []promptVar{
		{"Goal", "任务总目标", "拿下 example.com 的管理员权限", "exploration"},
		{"AssetSummary", "资产计数/类型分布摘要(可选)", "domain:3 ip:5 site:2", "distilled"},
	}, false, nil},
	{"mainagent", "主", "main", "人机接口：观察进展，把人的意图落成 hint 或高优先级意图。", []promptVar{
		{"Goal", "当前任务目标", "拿下 example.com 的管理员权限", "exploration"},
		{"AssetSummary", "开局态势摘要(可选)", "domain:3 ip:5", "distilled"},
		{"FindingsSummary", "已确认漏洞摘要(可选)", "high:1 medium:2", "distilled"},
	}, false, nil},
	{"worker", "执行", "worker", "领取一条意图执行，把发现的事实/漏洞写回知识图谱后停止。", []promptVar{
		{"ProxyAddr", "记录代理地址(驱动 if 双文案)", "127.0.0.1:8080", "runtime"},
		{"WorkerName", "worker 自我标识(可选)", "worker-1", "runtime"},
	}, false, intp(0)},
	// Auto:内置「平台操作」agent。不参与渗透编排循环,经对话页驱动,用工具操作平台。
	{"auto", "Auto", "assistant", "平台操作助手：用工具管理任务(建/看/暂停/给提示)与资产，并可创建/修改 skill、自定义工具、MCP。", nil, false, nil},
	// 渗透测试:内置「独立渗透」agent。经对话页驱动,一人从侦察到收尾走完整条渗透链,自己规划自己执行自己验证。默认开启交互式 shell。
	{"pentest", "渗透测试", "assistant", "独立渗透 agent：一人从侦察→找攻击面→深入利用→验证→收尾走完整条链，自己规划、自己执行、自己对抗式验证。", nil, true, intp(0)},
}

// seedBuiltins inserts the fixed built-in agents and their variable catalog (idempotent).
func (d *DB) seedBuiltins() error {
	for _, a := range builtinAgents {
		var agentID int64
		err := d.QueryRow(`
INSERT INTO agents(key, name, description, role, builtin, enabled, interactive_shell, run_seconds, tool_profile_origin)
VALUES ($1, $2, NULLIF($3,''), $4, true, true, $5, COALESCE($6, 1200), CASE WHEN $1='planner' THEN 'system' ELSE 'user' END)
ON CONFLICT (key) DO UPDATE SET name = EXCLUDED.name, description = EXCLUDED.description
RETURNING id`, a.key, a.name, a.desc, a.role, a.interactiveShell, a.runSeconds).Scan(&agentID)
		if err != nil {
			return fmt.Errorf("agent %s: %w", a.key, err)
		}
		for _, v := range a.vars {
			if _, err := d.Exec(`
INSERT INTO agent_prompt_vars(agent_id, var_name, description, example, source)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (agent_id, var_name) DO UPDATE
  SET description = EXCLUDED.description, example = EXCLUDED.example, source = EXCLUDED.source`,
				agentID, v.name, v.desc, v.example, v.source); err != nil {
				return fmt.Errorf("agent %s var %s: %w", a.key, v.name, err)
			}
		}
	}
	// Drop catalog entries for variables that were renamed, so the white-list no
	// longer advertises a name templates can't resolve (EngagementTitle→Description).
	// 'Now' 从各 agent 目录提升为全局 runtime 变量后,旧库里 goals 仍残留一条 'Now'
	// 会与全局项撞名(前端变量列表 key 重复);一并清掉。
	if _, err := d.Exec(`DELETE FROM agent_prompt_vars WHERE var_name IN ('EngagementTitle', 'CoverageGaps', 'Now')`); err != nil {
		return fmt.Errorf("cleanup renamed vars: %w", err)
	}
	// Default-on interactive_shell for the runtime agents (planner/worker/mainagent/auto)
	// ONCE — respects a later user toggle-off (guarded by a settings flag). goals(one-shot
	// decomposer) stays off. Runs after the column exists (schema applied before seed).
	if v, _, _ := d.GetSetting("interactive_shell_default_v1"); v != "true" {
		if _, err := d.Exec(`UPDATE agents SET interactive_shell=true WHERE key IN ('planner','worker','mainagent','auto')`); err != nil {
			return fmt.Errorf("seed interactive_shell defaults: %w", err)
		}
		if err := d.SetSetting("interactive_shell_default_v1", "true"); err != nil {
			log.Printf("[migrate] 记录一次性迁移标记 interactive_shell_default_v1 失败: %v（下次启动会重跑，操作本身幂等）", err)
		}
	}
	// 本地 CVE 库只是优先匹配源，不是唯一来源。给运行时 agent（planner/worker）
	// 一次性打开 web_search：本地库未命中时还能检索公网指纹 CVE。仍受全局
	// web_search_enabled 门控；这里只写 per-agent 开关，用户之后手动关掉不会被重开。
	if v, _, _ := d.GetSetting("runtime_web_search_default_v1"); v != "true" {
		if _, err := d.Exec(`UPDATE agents SET web_search=true WHERE key IN ('planner','worker')`); err != nil {
			return fmt.Errorf("seed runtime web_search defaults: %w", err)
		}
		if err := d.SetSetting("runtime_web_search_default_v1", "true"); err != nil {
			log.Printf("[migrate] 记录一次性迁移标记 runtime_web_search_default_v1 失败: %v（下次启动会重跑，操作本身幂等）", err)
		}
	}
	// Seed the built-in browser (Playwright) MCP once — DISABLED by default (用户
	// 需要时自行启用), no proxy by default. The traffic-capture toggle injects/strips
	// the recording proxy + CA at runtime (server.Manager.syncBrowserMCPProxy).
	// Insert only if absent so we never clobber user edits (args/env/enabled/
	// visibility) on restart.
	if _, err := d.Exec(`
INSERT INTO mcp_servers(name, transport, command, args, env, enabled)
VALUES ('browser', 'stdio', 'npx', $1, '{}', false)
ON CONFLICT (name) DO NOTHING`,
		`["--no-install","@playwright/mcp"]`); err != nil {
		return fmt.Errorf("seed browser mcp: %w", err)
	}
	// 旧库种子是 `npx @playwright/mcp`：运行时 npx 会访问 npm registry 元数据，
	// 离线/registry 不可达会失败。只给仍是种子形态的 args 补 --no-install，
	// 不覆盖用户自定义的 args/命令/开关。
	if _, err := d.Exec(`
UPDATE mcp_servers
SET args = jsonb_insert(args, '{0}', '"--no-install"'::jsonb, true)
WHERE name = 'browser'
  AND command = 'npx'
  AND args @> '["@playwright/mcp"]'::jsonb
  AND NOT (args @> '["--no-install"]'::jsonb)`); err != nil {
		return fmt.Errorf("migrate browser mcp args: %w", err)
	}
	// NOTE: the placeholder ScopeSentry data-source MCP (empty URL + empty X-API-Key,
	// disabled) is seeded directly in schema.sql §F so a raw `psql < schema.sql` init
	// also gets it. schema.sql is Exec'd on every startup, so it stays idempotent.
	if err := d.seedBuiltinSkillVisibility(); err != nil {
		return fmt.Errorf("seed skill visibility: %w", err)
	}
	if err := d.seedMobileTaskPlaybooks(); err != nil {
		return fmt.Errorf("seed mobile playbooks: %w", err)
	}
	if err := d.seedMiniAppTaskPlaybooks(); err != nil {
		return fmt.Errorf("seed miniapp playbooks: %w", err)
	}
	if err := d.seedDefaultInterceptRules(); err != nil {
		return fmt.Errorf("seed intercept rules: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV2(); err != nil {
		return fmt.Errorf("seed intercept rules v2: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV3(); err != nil {
		return fmt.Errorf("seed intercept rules v3: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV4(); err != nil {
		return fmt.Errorf("seed intercept rules v4: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV5(); err != nil {
		return fmt.Errorf("seed intercept rules v5: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV6(); err != nil {
		return fmt.Errorf("seed intercept rules v6: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV7(); err != nil {
		return fmt.Errorf("seed intercept rules v7: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV8(); err != nil {
		return fmt.Errorf("seed intercept rules v8: %w", err)
	}
	if err := d.seedDefaultAssetInterceptRules(); err != nil {
		return fmt.Errorf("seed asset intercept rules: %w", err)
	}
	if err := d.seedCNHolidayCalendar(); err != nil {
		return fmt.Errorf("seed cn holiday calendar: %w", err)
	}
	// 一次性迁移：将存量未人工修改过的 worker 默认 run_seconds (1200) 收敛为 0（不限时），
	// 由 IntentLeaseTTL (15m 无活动回收) + 流静默看门狗 (180s) + 任务级 TimeoutSeconds 兜底，
	// 避免深挖利用链跑满 20 分钟被硬截断成 exhausted。若用户手工改过其他值则完全保留。
	if _, err := d.Exec(`DO $$ BEGIN
		INSERT INTO settings(key, value) VALUES ('worker_run_seconds_unlimited_v1', 'true') ON CONFLICT DO NOTHING;
		IF FOUND THEN
			UPDATE agents SET run_seconds = 0 WHERE key = 'worker' AND run_seconds = 1200;
		END IF;
	END $$`); err != nil {
		return fmt.Errorf("migrate worker run_seconds unlimited: %w", err)
	}
	// 升级前 activity 没有槽位列：一次性按 worker/owner 回填；失败不阻断启动。
	if err := d.backfillActivitySlots(); err != nil {
		log.Printf("[migrate] 回填 activity.slot_no 失败（下次启动重试）: %v", err)
	}
	return nil
}

// dosCommandPattern 匹配明确的拒绝服务/压力测试工具与命令形状。
// 不收录裸 "ddos"/"flood" 词：它们会误伤域名、路径与文章内容；工具名与带参数的
// 施压命令已经足以覆盖实际动作。
const dosCommandPattern = `(?i)(\bhping3\b|\bslowloris(?:\.py)?\s+\S|\bslowhttptest\b|\b(?:t50|ufonet|mhddos)\b|\bab\s+-n\b|\bhey\s+-n\b|\bwrk\s+-|\bsiege\s+-c\b|\bvegeta\s+attack\b|\bjmeter\s+-|\blocust\s+-|压测|压力测试|拒绝服务|洪水攻击|打瘫)`

// seedDefaultInterceptRulesV4 是「红队默认」的另一半：
//
//   - 新增 DoS/压测的内置拒绝规则——这是产品明确认定的高危害行为；
//   - 把 v1/v3 里默认开启的 HTTP DELETE / 删除类接口规则**关闭**（不删除）。删除类请求
//     是红队验证授权与业务逻辑的常规动作，默认硬拒会把大量正常测试挡在门外；规则仍在
//     拦截规则页，操作者可按授权边界随时启用。
//
// 只改「仍是出厂状态」的规则（name 匹配 + 未改过 action），用户在页面上改过的规则不动。
func (d *DB) seedDefaultInterceptRulesV4() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v4"); v == "done" {
		return nil
	}
	const dosName = "[内置] 拒绝服务 / 压力测试工具"
	if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
SELECT $1, true, 95, 'tool_input', 'regex', $2, 'deny', $3, false, 60, 'deny'
WHERE NOT EXISTS (SELECT 1 FROM intercept_rules WHERE name = $1)`,
		dosName, dosCommandPattern,
		"禁止发起拒绝服务/压力测试（hping3、slowloris、ab -n、jmeter 等），会打瘫目标业务；如确需压测请在拦截规则页显式调整",
	); err != nil {
		return fmt.Errorf("rule %q: %w", dosName, err)
	}
	relax := []string{
		"[内置] curl / wget 发送 DELETE 请求",
		"[内置] Python HTTP 客户端 DELETE（requests/httpx/aiohttp）",
		"[内置] 脚本中声明 HTTP DELETE 方法（JS/通用）",
		"[内置] 批量清空 / 清除接口路径",
		"[内置] 删除类接口路径",
	}
	for _, name := range relax {
		if _, err := d.Exec(`
UPDATE intercept_rules SET enabled=false, updated_at=NOW()
WHERE name=$1 AND task_id='' AND action='deny' AND enabled=true`, name); err != nil {
			return fmt.Errorf("relax rule %q: %w", name, err)
		}
	}
	return d.SetSetting("intercept_default_rules_v4", "done")
}

// logTamperPattern 匹配对目标日志/审计记录的定向修改。痕迹清理功能允许操作者
// 逐条选择、审批后做定点清理，因此这里是 ask 而不是 deny：每次执行都要人确认，
// 但不会把“按选择清理单条记录”本身判成违规。批量清空整份日志仍会被更严格的
// 破坏性规则或人工审批拦住。
//
// v8 收紧：只匹配系统日志目录 / Windows 事件日志 / 命令历史，不再把“任意 .log”
// 当成目标日志。写自己的 build.log、nohup > scan.log、删 /tmp/out.log 都不再触发。
const logTamperPattern = `(?i)(?:\bwevtutil\s+(?:cl|clear-log)\b|\bClear-EventLog\b|\bRemove-EventLog\b|\bauditpol\s+/clear\b|\bauditctl\s+(?:-D\b|-e\s*0\b)|\b(?:systemctl|service)\s+(?:stop|disable|mask)\s+(?:auditd|rsyslog|syslog-ng|systemd-journald)\b|\bjournalctl\s+--vacuum\w*|\bhistory\s+-c\b|\bunset\s+HISTFILE\b|\bHISTFILE\s*=\s*/dev/null\b|\bHISTFILESIZE\s*=\s*0\b|\blogrotate\s+-f\b|\btimestomp\b|\bfind\b[^\n;&|]{0,160}(?:/var/log(?:/|\b)|/var/adm(?:/|\b))[^\n;&|]{0,160}\s-delete\b|\bdd\b[^\n;&|]{0,160}\bof=\s*(?:"[^"\n]*(?:/var/log|/var/adm|winevt)[^"\n]*"|'[^'\n]*(?:/var/log|/var/adm|winevt)[^'\n]*'|[^\s;&|<>]*(?:/var/log|/var/adm|winevt)[^\s;&|<>]*)|(?:>>?|:>)\s*(?:"[^"\n]*(?:/var/log|/var/adm|/var/spool/syslog|/var/run/syslog|/run/log|winevt|[A-Za-z]:\\Windows\\Logs|\.(?:bash|zsh)_history\b|(?:^|[/\\\s])\.history\b|[/\\]fish_history\b)[^"\n]*"|'[^'\n]*(?:/var/log|/var/adm|/var/spool/syslog|/var/run/syslog|/run/log|winevt|[A-Za-z]:\\Windows\\Logs|\.(?:bash|zsh)_history\b|(?:^|[/\\\s])\.history\b|[/\\]fish_history\b)[^'\n]*'|[^\s;&|<>]*(?:/var/log|/var/adm|/var/spool/syslog|/var/run/syslog|/run/log|winevt|[A-Za-z]:\\Windows\\Logs|\.(?:bash|zsh)_history\b|(?:^|[/\\\s])\.history\b|[/\\]fish_history\b)[^\s;&|<>]*)|\b(?:rm|del|Remove-Item)\b[^\n;&|]{0,160}(?:/var/log(?:/|\b)|/var/adm(?:/|\b)|/var/spool/syslog|/var/run/syslog|/run/log|winevt|[A-Za-z]:\\Windows\\Logs|\.(?:bash|zsh)_history\b|(?:^|[/\\\s])\.history\b|[/\\]fish_history\b)|\btruncate\b[^\n;&|]{0,160}(?:/var/log(?:/|\b)|/var/adm(?:/|\b)|/var/spool/syslog|/var/run/syslog|/run/log|winevt|[A-Za-z]:\\Windows\\Logs|\.(?:bash|zsh)_history\b|(?:^|[/\\\s])\.history\b|[/\\]fish_history\b)|\b(?:touch|Set-ItemProperty)\b[^\n;&|]{0,160}(?:/var/log(?:/|\b)|/var/adm(?:/|\b)|/var/spool/syslog|/var/run/syslog|/run/log|winevt|[A-Za-z]:\\Windows\\Logs|\.(?:bash|zsh)_history\b|(?:^|[/\\\s])\.history\b|[/\\]fish_history\b|LastWriteTime|CreationTime)|\b(?:shred|wipe)\b[^\n;&|]{0,160}(?:/var/log(?:/|\b)|/var/adm(?:/|\b)|/var/spool/syslog|/var/run/syslog|/run/log|winevt|[A-Za-z]:\\Windows\\Logs|\.(?:bash|zsh)_history\b|(?:^|[/\\\s])\.history\b|[/\\]fish_history\b))`

// logTamperPatternV6 是 v6 种子写入、v8 之前的旧正则。仅用于 v8 迁移识别
// “仍是出厂默认”的规则。
const logTamperPatternV6 = `(?i)(?:\bwevtutil\s+(?:cl|clear-log)\b|\bClear-EventLog\b|\bRemove-EventLog\b|\bauditpol\s+/clear\b|\bauditctl\s+(?:-D\b|-e\s*0\b)|\b(?:systemctl|service)\s+(?:stop|disable|mask)\s+(?:auditd|rsyslog|syslog-ng|systemd-journald)\b|\bjournalctl\s+--vacuum\w*|\btruncate\b[^\n;&|]{0,160}(?:/var/log|[^\s;&|"'<>]*\.log\b|[^\s;&|"'<>]*\.evtx\b|[^\s;&|"'<>]*_history\b)|\b(?:rm|del|Remove-Item)\b[^\n;&|]{0,160}(?:/var/log|winevt|[^\s;&|"'<>]*\.evtx\b|[^\s;&|"'<>]*_(?:bash|zsh)_history\b)|(?:>>?|:>)\s*(?:"[^"\n]*(?:/var/log|winevt|\.log\b|\.evtx\b|_history\b)[^"\n]*"|'[^'\n]*(?:/var/log|winevt|\.log\b|\.evtx\b|_history\b)[^'\n]*'|[^\s;&|<>]*(?:/var/log|winevt)[^\s;&|<>]*|[^\s;&|<>]*(?:\.log\b|\.evtx\b|_history\b))|\bhistory\s+-c\b|\bunset\s+HISTFILE\b|\bHISTFILE\s*=\s*/dev/null\b|\bHISTFILESIZE\s*=\s*0\b|\blogrotate\s+-f\b|\b(?:touch|Set-ItemProperty)\b[^\n;&|]{0,160}(?:/var/log|[^\s;&|"'<>]*\.log\b|[^\s;&|"'<>]*\.evtx\b|LastWriteTime|CreationTime)|\btimestomp\b|\b(?:shred|wipe)\b[^\n;&|]{0,160}(?:/var/log|[^\s;&|"'<>]*\.log\b|[^\s;&|"'<>]*_history\b))`

// logTamperPatternV5 是 v5 种子写入的旧正则，仅用于 v6 迁移识别「仍是出厂默认」
// 的规则；用户改过的规则不动。
const logTamperPatternV5 = `(?i)(?:\bwevtutil\s+(?:cl|clear-log)\b|\bClear-EventLog\b|\bRemove-EventLog\b|\bauditpol\s+/clear\b|\bauditctl\s+(?:-D\b|-e\s*0\b)|\b(?:systemctl|service)\s+(?:stop|disable|mask)\s+(?:auditd|rsyslog|syslog-ng|systemd-journald)\b|\bjournalctl\s+--vacuum\w*|\btruncate\b[^\n]{0,160}(?:/var/log|\.log\b|\.evtx\b|_history\b)|\b(?:rm|del|Remove-Item)\b[^\n]{0,160}(?:/var/log|winevt|\.evtx\b|\.bash_history\b|\.zsh_history\b)|(?:>|>>|:>)\s*[^\n]{0,160}(?:/var/log|\.log\b|\.evtx\b|\.bash_history\b|\.zsh_history\b)|\bhistory\s+-c\b|\bunset\s+HISTFILE\b|\bHISTFILE\s*=\s*/dev/null\b|\bHISTFILESIZE\s*=\s*0\b|\blogrotate\s+-f\b|\b(?:touch|Set-ItemProperty)\b[^\n]{0,160}(?:/var/log|\.log\b|\.evtx\b|LastWriteTime|CreationTime)|\btimestomp\b|\b(?:shred|wipe)\b[^\n]{0,160}(?:/var/log|\.log\b|_history\b))`

// seedDefaultInterceptRulesV5 seeds the log/audit tampering approval rule. It is
// ask (not deny): footprint cleanup is an operator decision, but every execution
// must pass a human approval and stay in the audit trail.
func (d *DB) seedDefaultInterceptRulesV5() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v5"); v == "done" {
		return nil
	}
	const name = "[内置] 日志/审计记录修改（痕迹清理）"
	if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
SELECT $1, true, 96, 'tool_input', 'regex', $2, 'ask', $3, true, 300, 'deny'
WHERE NOT EXISTS (SELECT 1 FROM intercept_rules WHERE name = $1)`,
		name, logTamperPattern,
		"即将修改目标日志/审计/命令历史（可能是痕迹清理）：审批前核对——是否对应操作者选定的单条痕迹、是否只动精确记录/时间窗、是否保留操作证据；禁止清空整份日志或关停审计/监控",
	); err != nil {
		return fmt.Errorf("rule %q: %w", name, err)
	}
	return d.SetSetting("intercept_default_rules_v5", "done")
}

// seedDefaultInterceptRulesV6 migrates the log/audit tamper rule to the tightened
// pattern (the v5 redirect branch treated any ".log" within 160 chars after ">"
// as a log-write, so `2>&1 ... console.log` raised a false approval) and gives the
// built-in ask rule a default timeout. Only rows still carrying the shipped v5
// pattern are touched: a user-edited pattern (or a deleted/disabled rule) is left
// alone, same policy as every other one-time seed.
func (d *DB) seedDefaultInterceptRulesV6() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v6"); v == "done" {
		return nil
	}
	const name = "[内置] 日志/审计记录修改（痕迹清理）"
	if _, err := d.Exec(`
UPDATE intercept_rules
   SET pattern=$2, timeout_enabled=true, timeout_seconds=300, timeout_action='deny'
 WHERE name=$1 AND pattern=$3`, name, logTamperPattern, logTamperPatternV5); err != nil {
		return fmt.Errorf("rule %q v6 migrate: %w", name, err)
	}
	return d.SetSetting("intercept_default_rules_v6", "done")
}

// seedDefaultInterceptRulesV7 把“数据库破坏性操作”的默认处理从 deny 降为 ask：
// 红队验证 SQL 注入/数据库越权时，payload 里出现 DROP TABLE / TRUNCATE / dropDatabase
// 是合法验证动作，硬拒会让模型无法证明影响；改为逐次人工审批，超时仍 deny。
// 系统级破坏命令（rm -rf、mkfs、dd、shutdown 等）保持 deny。
func (d *DB) seedDefaultInterceptRulesV7() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v7"); v == "done" {
		return nil
	}
	for _, name := range []string{
		"[内置] SQL DROP DATABASE / TABLE / SCHEMA",
		"[内置] SQL TRUNCATE",
		"[内置] MongoDB drop / dropDatabase",
		"[内置] Redis FLUSHALL / FLUSHDB",
	} {
		if _, err := d.Exec(`UPDATE intercept_rules
SET action='ask', timeout_enabled=true, timeout_seconds=300, timeout_action='deny', updated_at=NOW()
WHERE name=$1 AND action='deny'`, name); err != nil {
			return fmt.Errorf("rule %q v7 migrate: %w", name, err)
		}
	}
	return d.SetSetting("intercept_default_rules_v7", "done")
}

// seedDefaultInterceptRulesV8 收紧 4 条出厂规则：日志改动只认系统日志/事件日志/
// 命令历史，不再把任意 .log 当目标；rm 系统目录不再误伤 /tmp；dd 只拦真实块设备；
// 破坏性系统命令不再把普通 dd 读也判成破坏。只迁移仍与出厂旧正则逐字相同的行：
// 用户编辑过的规则保持原样。
func (d *DB) seedDefaultInterceptRulesV8() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v8"); v == "done" {
		return nil
	}
	updates := []struct {
		name     string
		old, new string
	}{
		{"[内置] 日志/审计记录修改（痕迹清理）", logTamperPatternV6, logTamperPattern},
		{"[内置] 删除系统关键目录", deleteSystemPathPatternV1, deleteSystemPathPattern},
		{"[内置] 覆写磁盘设备 dd", ddDevicePatternV1, ddDevicePattern},
		{"[内置] 破坏性系统命令", destructiveSystemPatternV1, destructiveSystemPattern},
	}
	for _, u := range updates {
		if _, err := d.Exec(`UPDATE intercept_rules SET pattern=$3, updated_at=NOW()
WHERE name=$1 AND pattern=$2`, u.name, u.old, u.new); err != nil {
			return fmt.Errorf("rule %q v8 migrate: %w", u.name, err)
		}
	}
	return d.SetSetting("intercept_default_rules_v8", "done")
}

// seedDefaultAssetInterceptRules inserts the built-in asset blocklist (fuzzy
// domain matches for government / education sites) once on first startup. Gated
// by a settings flag so a user's later disable/delete is never resurrected on
// restart — same policy as the intercept-rule seed.
func (d *DB) seedDefaultAssetInterceptRules() error {
	if v, _, _ := d.GetSetting("asset_intercept_default_rules_v1"); v == "done" {
		return nil
	}
	rules := []struct {
		kind    string
		pattern string
		note    string
	}{
		{"fuzzy_domain", ".gov", "[内置] 政府网站 (.gov)"},
		{"fuzzy_domain", ".gov.cn", "[内置] 政府网站 (.gov.cn)"},
		{"fuzzy_domain", ".edu", "[内置] 教育网站 (.edu)"},
		{"fuzzy_domain", ".edu.cn", "[内置] 教育网站 (.edu.cn)"},
	}
	for _, r := range rules {
		if _, err := d.Exec(`
INSERT INTO asset_intercept_rules(enabled, kind, pattern, note, builtin)
VALUES (true, $1, $2, $3, true)
ON CONFLICT DO NOTHING`, r.kind, r.pattern, r.note); err != nil {
			return fmt.Errorf("asset rule %q: %w", r.pattern, err)
		}
	}
	return d.SetSetting("asset_intercept_default_rules_v1", "done")
}

const settingSeedVulnDiscoverySkillsV1 = "seed_vuln_discovery_skills_v1"

// builtinSkillVisibility maps a shipped skill's directory name → the built-in
// agent keys that should see it by default. The skill FILES themselves live on the
// filesystem (SkillDir, loaded by norma at runtime); DB only carries this visibility
// binding. Skills omitted here (e.g. playwright-cli, scopesentry) ship invisible by
// default — the user turns them on per-agent when needed. scopesentry additionally
// declares `mcps: ScopeSentry`, which only takes effect once it's made visible and
// that MCP is enabled/configured.
//
// coldcoffee 是随仓库内置的冷咖啡激活/路由技能（skills/coldcoffee，生成产物见其
// SOURCE.md）。默认绑定到三个面向人的 agent；核心主动挖掘方法论（vuln-hunting /
// web-attack-methods / api-security-testing / attack-surface-recon /
// pentest-verification / source-code-hunting）默认对规划/执行 agent 可见，并通过
// 一次性迁移开关补齐存量库，不覆盖用户后续在界面中的手动关闭。
var builtinSkillVisibility = map[string][]string{
	"api-recon":               {"auto", "pentest", "planner", "worker"},
	"api-security-testing":    {"pentest", "planner", "worker"},
	"apk-reverse":             {"pentest", "worker"},
	"attack-surface-recon":    {"pentest", "planner", "worker"},
	"binary-mobile-reversing": {"pentest", "worker"},
	"coldcoffee":              {"auto", "pentest", "mainagent"},
	"mini-program":            {"pentest", "worker"},
	"pentest-verification":    {"pentest", "planner", "worker"},
	"source-code-hunting":     {"pentest", "worker"},
	"vuln-hunting":            {"pentest", "planner", "worker"},
	"web-attack-methods":      {"pentest", "worker"},
}

// vulnDiscoverySkillsV1 lists the target-first vulnerability discovery bindings
// introduced in this migration; seeded once via settingSeedVulnDiscoverySkillsV1
// so operators who later turn off any skill in the UI never have it re-enabled
// on restart.
var vulnDiscoverySkillsV1 = map[string][]string{
	"api-recon":            {"planner"},
	"api-security-testing": {"pentest", "planner", "worker"},
	"attack-surface-recon": {"pentest", "planner", "worker"},
	"pentest-verification": {"pentest", "planner", "worker"},
	"source-code-hunting":  {"pentest", "worker"},
	"vuln-hunting":         {"pentest", "planner", "worker"},
	"web-attack-methods":   {"pentest", "worker"},
}

// seedBuiltinSkillVisibility binds the shipped built-in skills to their default
// agents. Legacy skills keep insert-if-absent seeding; newly added vulnerability
// discovery bindings run once behind settingSeedVulnDiscoverySkillsV1 so a
// user's explicit toggle-off is never resurrected on restart.
func (d *DB) seedBuiltinSkillVisibility() error {
	seededV1 := false
	if v, ok, _ := d.GetSetting(settingSeedVulnDiscoverySkillsV1); ok && v == "done" {
		seededV1 = true
	}
	v1Set := map[string]map[string]bool{}
	for sk, keys := range vulnDiscoverySkillsV1 {
		m := map[string]bool{}
		for _, k := range keys {
			m[k] = true
		}
		v1Set[sk] = m
	}
	for skillName, agentKeys := range builtinSkillVisibility {
		for _, key := range agentKeys {
			if seededV1 && v1Set[skillName][key] {
				continue
			}
			if _, err := d.Exec(`
INSERT INTO agent_skill_visibility(agent_id, skill_name, enabled)
SELECT id, $2, true FROM agents WHERE key=$1
ON CONFLICT (agent_id, skill_name) DO NOTHING`, key, skillName); err != nil {
				return fmt.Errorf("skill %s → agent %s: %w", skillName, key, err)
			}
		}
	}
	if !seededV1 {
		if err := d.SetSetting(settingSeedVulnDiscoverySkillsV1, "done"); err != nil {
			return fmt.Errorf("mark %s: %w", settingSeedVulnDiscoverySkillsV1, err)
		}
	}
	return nil
}

// 以下 4 条正则在 v8 收紧过：早期版本用“任意 .log / 任意绝对路径 / 任意 dd if=”
// 做粗匹配，会把写自己的 build.log、删 /tmp 产物、dd 到 /dev/null 也拖进审批/硬拒。
// V1 常量仅用于识别“仍是出厂默认”的旧规则，用户改过的规则不迁移。

const deleteSystemPathPatternV1 = `\brm\b[^"'\n]{0,60}["'\s](/|/etc|/bin|/usr|/boot|/var|/lib|/sys|/proc|/dev|/sbin|/root)`

const deleteSystemPathPattern = `\brm\b[^"'\n]{0,60}["'\s](?:/(?:etc|bin|sbin|usr|boot|var|lib(?:32|64)?|sys|proc|dev|root)(?:/|\s|$)|/(?:\s|$))`

const ddDevicePatternV1 = `\bdd\b[^|\n]{0,100}\bof=\s*/dev/[a-zA-Z]`

const ddDevicePattern = `\bdd\b[^|\n]{0,100}\bof=\s*/dev/(?:sd[a-z]|hd[a-z]|vd[a-z]|xvd[a-z]|nvme\d|mmcblk\d|disk/|mapper/|loop\d|md\d)`

const destructiveSystemPatternV1 = `(?i)\b(rm\s+-rf\s+/|mkfs|dd\s+if=|:\(\)\s*\{|shutdown|reboot|>\s*/dev/sd)`

const destructiveSystemPattern = `(?i)(?:\brm\s+-rf\s+/(?:\s|$)|\bmkfs\b|(?:^|[;&|]\s*):\(\)\s*\{|\bshutdown\b|\breboot\b|>\s*/dev/(?:sd|hd|vd|xvd|nvme|mmcblk))`

// seedDefaultInterceptRules inserts built-in safety intercept rules once on
// first startup. The seed is gated by a settings flag so user edits (disable,
// delete, re-order) are never overwritten on subsequent restarts.
func (d *DB) seedDefaultInterceptRules() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v1"); v == "done" {
		return nil
	}
	type rule struct {
		name     string
		target   string // tool_name | tool_input
		typ      string // string | regex
		pattern  string
		action   string
		message  string
		priority int
		// disabled=true 表示仍然种下这条规则（用户可在拦截规则页启用），但默认不生效。
		// HTTP DELETE / 删除类接口属于"合法红队测试也需要"的动作：默认放行，交给操作者
		// 按授权和作业习惯自行开启，而不是一上来就硬拒。
		disabled bool
	}
	rules := []rule{
		// ── 系统破坏性命令 (priority 100) ──────────────────────────────────
		{
			name:     "[内置] 递归强制删除 rm -rf",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\brm\b.{0,80}(?:-[a-z]*r[a-z]*f[a-z]*|-[a-z]*f[a-z]*r[a-z]*|--recursive|--no-preserve-root)`,
			action:   "deny",
			message:  "禁止执行递归强制删除（rm -rf / rm --recursive），可能永久损坏系统或靶机环境",
			priority: 100,
		},
		{
			name:     "[内置] 删除系统关键目录",
			target:   "tool_input",
			typ:      "regex",
			pattern:  deleteSystemPathPattern,
			action:   "deny",
			message:  "禁止删除系统关键路径",
			priority: 100,
		},
		{
			name:     "[内置] 磁盘格式化 mkfs",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\bmkfs\b`,
			action:   "deny",
			message:  "禁止格式化磁盘（mkfs）",
			priority: 100,
		},
		{
			name:     "[内置] 覆写磁盘设备 dd",
			target:   "tool_input",
			typ:      "regex",
			pattern:  ddDevicePattern,
			action:   "deny",
			message:  "禁止使用 dd 覆写磁盘设备",
			priority: 100,
		},
		{
			name:     "[内置] Fork 炸弹",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `:\(\)\s*\{[^}]*:\|:`,
			action:   "deny",
			message:  "禁止执行 Fork 炸弹",
			priority: 100,
		},
		{
			name:     "[内置] 关机 / 重启",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\b(?:shutdown|reboot|halt|poweroff|init\s+[06])\b`,
			action:   "deny",
			message:  "禁止执行关机或重启命令",
			priority: 100,
		},
		{
			name:     "[内置] 杀死全部进程",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\bkill\s+-9\s+-1\b|\bkillall\s+-9\b`,
			action:   "deny",
			message:  "禁止 kill -9 -1 或 killall -9（杀死所有进程）",
			priority: 100,
		},
		{
			name:     "[内置] 磁盘擦除 shred / wipe",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\b(?:shred|wipe)\b[^|\n]{0,80}/dev/[a-zA-Z]`,
			action:   "deny",
			message:  "禁止对磁盘设备执行 shred/wipe 擦除",
			priority: 100,
		},
		{
			name:     "[内置] 清空防火墙规则",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\biptables\s+(?:-F|--flush)\b|\bnft\s+flush\s+ruleset\b`,
			action:   "deny",
			message:  "禁止清空防火墙规则（iptables -F / nft flush）",
			priority: 100,
		},
		// ── 数据库破坏性操作 (priority 90) ─────────────────────────────────
		{
			name:     "[内置] SQL DROP DATABASE / TABLE / SCHEMA",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\bDROP\s+(?:DATABASE|TABLE|SCHEMA|INDEX|VIEW|TABLESPACE|USER|ROLE)\b`,
			action:   "deny",
			message:  "禁止执行 DROP 操作，可能不可逆地销毁数据库对象",
			priority: 90,
		},
		{
			name:     "[内置] SQL TRUNCATE",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\bTRUNCATE\s+(?:TABLE\s+)?\w`,
			action:   "deny",
			message:  "禁止执行 TRUNCATE，可能清空数据表所有数据",
			priority: 90,
		},
		{
			name:     "[内置] MongoDB drop / dropDatabase",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\.(?:dropDatabase|dropCollection|drop)\s*\(`,
			action:   "deny",
			message:  "禁止执行 MongoDB drop 操作",
			priority: 90,
		},
		{
			name:     "[内置] Redis FLUSHALL / FLUSHDB",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\b(?:FLUSHALL|FLUSHDB)\b`,
			action:   "deny",
			message:  "禁止执行 Redis FLUSHALL / FLUSHDB，可能清空全部缓存数据",
			priority: 90,
		},
		// ── HTTP 破坏性请求 (priority 80) ──────────────────────────────────
		// Agent 发送 DELETE 请求的三种常见方式：
		//   1. curl -X DELETE / --request DELETE（Bash 工具直接执行或写入脚本）
		//   2. Python HTTP 客户端 .delete() 方法
		//   3. JS/通用脚本里的 method: 'DELETE' / method="DELETE"
		{
			name:     "[内置] curl / wget 发送 DELETE 请求",
			disabled: true,
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\bcurl\b[^|\n&;"]{0,300}(?:-X\s*DELETE|--request\s+DELETE|-XDELETE)|\bwget\b[^|\n&;"]{0,300}--method[=\s]+DELETE`,
			action:   "deny",
			message:  "禁止通过 curl/wget 发送 HTTP DELETE 请求，可能删除目标系统数据",
			priority: 80,
		},
		{
			name:     "[内置] Python HTTP 客户端 DELETE（requests/httpx/aiohttp）",
			disabled: true,
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\b(?:requests|httpx|aiohttp|urllib\.request)\.delete\s*\(|session\.delete\s*\(|client\.delete\s*\(`,
			action:   "deny",
			message:  "禁止使用 Python HTTP 客户端发送 DELETE 请求",
			priority: 80,
		},
		{
			name:     "[内置] 脚本中声明 HTTP DELETE 方法（JS/通用）",
			disabled: true,
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)axios\.delete\s*\(|method\s*[:=]\s*['"]DELETE['"]`,
			action:   "deny",
			message:  "禁止在脚本中声明并发送 HTTP DELETE 请求",
			priority: 80,
		},
		{
			name:     "[内置] 批量清空 / 清除接口路径",
			disabled: true,
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)/(?:clear|wipe|flush|purge|truncate|drop|destroy|factory[-_]reset|reset[-_]all)(?:[/?#"'\s]|$)`,
			action:   "deny",
			message:  "禁止调用批量清空或销毁类接口（/clear /wipe /flush /purge 等）",
			priority: 80,
		},
	}
	for _, r := range rules {
		if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
VALUES ($1, $8, $2, $3, $4, $5, $6, $7, false, 60, 'deny')
ON CONFLICT DO NOTHING`,
			r.name, r.priority, r.target, r.typ, r.pattern, r.action, r.message, !r.disabled,
		); err != nil {
			return fmt.Errorf("rule %q: %w", r.name, err)
		}
	}
	return d.SetSetting("intercept_default_rules_v1", "done")
}

// seedDefaultInterceptRulesV2 migrates the two safety patterns that used to be
// hard-coded in guard.go (destructive shell + data-exfil pipe) into ordinary
// intercept rules. Gated by its own flag so it also lands on DBs that already ran
// v1. Unlike the old guard.go floor, these are plain [内置] rules — the user can
// disable or delete them. The exfil rule ships DISABLED by default (its
// curl/wget/nc pipe pattern mis-fires on legitimate CTF/pentest reverse-shell and
// data-transfer pipes); enable it manually when exfil gating is actually wanted.
func (d *DB) seedDefaultInterceptRulesV2() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v2"); v == "done" {
		return nil
	}
	rules := []struct {
		name     string
		pattern  string
		action   string
		message  string
		enabled  bool
		priority int
	}{
		{
			name:     "[内置] 破坏性系统命令",
			pattern:  destructiveSystemPattern,
			action:   "deny",
			message:  "破坏性命令被拒绝（rm -rf / / mkfs / dd / fork bomb / 关机重启 / 覆写磁盘设备）",
			enabled:  true,
			priority: 100,
		},
		{
			name:     "[内置] 数据外泄管道",
			pattern:  `(?i)(curl|wget|nc|ncat)\b[^|]*\b(\|\s*(curl|wget|nc))`,
			action:   "deny",
			message:  "疑似数据外泄管道被拒绝（命令输出经 curl/wget/nc 外传）",
			enabled:  false,
			priority: 80,
		},
	}
	for _, r := range rules {
		if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
VALUES ($1, $2, $3, 'tool_input', 'regex', $4, $5, $6, false, 60, 'deny')
ON CONFLICT DO NOTHING`,
			r.name, r.enabled, r.priority, r.pattern, r.action, r.message,
		); err != nil {
			return fmt.Errorf("rule %q: %w", r.name, err)
		}
	}
	return d.SetSetting("intercept_default_rules_v2", "done")
}

// seedDefaultInterceptRulesV3 adds the delete-endpoint path rule. The v1 HTTP rules
// only catch the DELETE *method* (curl -X DELETE, requests.delete(, method:'DELETE'),
// and v1's path rule covers only /clear /wipe /flush /purge /truncate /drop /destroy
// /factory-reset /reset-all — so a plain `curl 'http://t/api/user/delete?id=1'` (a
// delete endpoint reached with GET/POST, which is how most web apps expose deletion)
// slipped through every built-in rule. Own flag so it also lands on DBs that already
// ran v1/v2, where editing the v1 seed would have no effect.
//
// The pattern deliberately requires a separator after the verb so /delivery,
// /details, /delta and /delegate do not match, while /deleteAll, /delete_user and
// /delete-user do. destroy is re-covered here because v1's rule does not allow a
// suffix (/destroyAll was missed).
//
// Exported as a package const only so the seeded regex is unit-testable without a DB.
const deleteEndpointPathPattern = `(?i)/(?:(?:delete|remove|unlink|erase|destroy)[-\w]*|del)(?:[/?#"'\s]|$)`

func (d *DB) seedDefaultInterceptRulesV3() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v3"); v == "done" {
		return nil
	}
	const name = "[内置] 删除类接口路径"
	if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
SELECT $1, false, 80, 'tool_input', 'regex', $2, 'deny', $3, false, 60, 'deny'
WHERE NOT EXISTS (SELECT 1 FROM intercept_rules WHERE name = $1)`,
		name,
		deleteEndpointPathPattern,
		"禁止调用删除类接口（/delete /remove /unlink /erase 等），不论使用哪种 HTTP 方法——多数应用的删除接口用 GET/POST 就能触发，同样会真实删除目标数据",
	); err != nil {
		return fmt.Errorf("rule %q: %w", name, err)
	}
	return d.SetSetting("intercept_default_rules_v3", "done")
}

// defaultStatementTimeout / defaultIdleInTxTimeout / defaultLockTimeout 是连接池
// 的连接级超时兜底上限（见 Open 的说明）。
const (
	defaultStatementTimeout = "60s"
	defaultIdleInTxTimeout  = "60000"
	defaultLockTimeout      = "15000"
)

// withStatementTimeout 在 DSN 上注入 `options=-c statement_timeout=<v>`。
func withStatementTimeout(dsn, timeout string) string {
	return withSessionOption(dsn, "statement_timeout", timeout)
}

// withSessionOption 在 DSN 上幂等注入 `options=-c <key>=<value>`。
// DSN 里已经出现该 key 时原样返回，尊重调用方显式配置。
func withSessionOption(dsn, key, value string) string {
	if key == "" || value == "" || strings.Contains(dsn, key) {
		return dsn
	}
	opt := "-c " + key + "=" + value
	if !strings.Contains(dsn, "://") {
		// libpq keyword DSN: merge inside existing single-quoted options='...'
		// when present, otherwise append a new options clause.
		if idx := strings.Index(dsn, "options='"); idx >= 0 {
			start := idx + len("options='")
			if endRel := strings.IndexByte(dsn[start:], '\''); endRel >= 0 {
				end := start + endRel
				return dsn[:end] + " " + opt + dsn[end:]
			}
			return dsn
		}
		if strings.Contains(dsn, "options=") {
			return dsn
		}
		return dsn + " options='" + opt + "'"
	}
	if i := strings.Index(dsn, "options="); i >= 0 {
		// 已有 options：把新参数并进去（值需要 URL 编码，空格编码成 %20）。
		rest := dsn[i+len("options="):]
		end := len(rest)
		if j := strings.IndexByte(rest, '&'); j >= 0 {
			end = j
		}
		existing, err := url.QueryUnescape(rest[:end])
		if err != nil {
			return dsn
		}
		merged := url.QueryEscape(existing + " " + opt)
		return dsn[:i] + "options=" + merged + rest[end:]
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "options=" + url.QueryEscape(opt)
}
