-- BLADE PostgreSQL schema (单一数据源)
-- 幂等：可重复执行（IF NOT EXISTS / OR REPLACE / DROP TRIGGER IF EXISTS）。

-- =====================================================================
-- 0. 通用：updated_at 触发器
-- =====================================================================
CREATE OR REPLACE FUNCTION set_updated_at() RETURNS trigger AS $$
BEGIN NEW.updated_at = now(); RETURN NEW; END;
$$ LANGUAGE plpgsql;

-- 安全的 text→inet 转换：非法值返回 NULL 而不是抛 22P02。assets.ip 是自由文本
-- (Agent / 资产 API 可能写进主机名)，裸转 a.ip::inet 会让单独一行脏数据把整条
-- 企业归属重算语句打挂。调用方用 try_inet(...) IS NULL 找出这些行并告警。
-- 不用 pg_input_is_valid 是因为那要 PG16+，这里要兼容更老的存量库。
CREATE OR REPLACE FUNCTION try_inet(value text) RETURNS inet AS $$
BEGIN
    RETURN value::inet;
EXCEPTION WHEN others THEN
    RETURN NULL;
END;
$$ LANGUAGE plpgsql IMMUTABLE STRICT;

-- =====================================================================
-- A. 资产层：companies / assets / company_scope
-- =====================================================================

CREATE TABLE IF NOT EXISTS companies (
    id         BIGSERIAL PRIMARY KEY,
    name       TEXT NOT NULL,
    nkey       TEXT NOT NULL UNIQUE,
    logo       TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_companies_nkey ON companies(nkey);
DROP TRIGGER IF EXISTS trg_companies_upd ON companies;
CREATE TRIGGER trg_companies_upd BEFORE UPDATE ON companies
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 资产同步批次：每次 CSV/AD/云/FOFA 等导入或外部同步一行，用于来源归因与回执。
CREATE TABLE IF NOT EXISTS asset_sync_batches (
    id            BIGSERIAL PRIMARY KEY,
    source        TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'running'
                  CHECK (status IN ('running','completed','failed')),
    total_count   INTEGER NOT NULL DEFAULT 0,
    created_count INTEGER NOT NULL DEFAULT 0,
    updated_count INTEGER NOT NULL DEFAULT 0,
    note          TEXT NOT NULL DEFAULT '',
    started_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at   TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_asset_sync_batches_source ON asset_sync_batches(source, started_at DESC);

CREATE TABLE IF NOT EXISTS assets (
    id              BIGSERIAL PRIMARY KEY,
    type            TEXT NOT NULL CHECK (type IN (
                        'root_domain','ip','subdomain','app','service','endpoint'
                    )),
    company_id      BIGINT REFERENCES companies(id) ON DELETE SET NULL,
    -- explicit: caller/user selected the company; scope: derived from company_scope.
    -- Existing installations are conservatively migrated as explicit so a scope
    -- rebuild can never erase a historical manual association.
    company_source  TEXT NOT NULL DEFAULT 'explicit'
                    CHECK (company_source IN ('explicit','scope')),
    task_ids        BIGINT[] NOT NULL DEFAULT '{}',
    domain          TEXT,
    root_domain     TEXT,
    ip              TEXT,
    c_segment       CIDR,
    port            INTEGER CHECK (port BETWEEN 1 AND 65535),
    icp             TEXT,
    bound_domains   TEXT[]  NOT NULL DEFAULT '{}',
    open_ports      JSONB[] NOT NULL DEFAULT '{}',
    record_type     TEXT,
    record_value    TEXT[],
    bundle_id       TEXT,
    app_name        TEXT,
    category        TEXT,
    app_description TEXT,
    app_icp         TEXT,
    url             TEXT,
    service_type    TEXT CHECK (service_type IN ('http','other')),
    service_name    TEXT,
    favicon_mmh3    TEXT,
    status_code     INTEGER,
    content_length  BIGINT,
    page_title      TEXT,
    technologies    TEXT[]  NOT NULL DEFAULT '{}',
    auth            JSONB[] NOT NULL DEFAULT '{}',
    method          TEXT,
    params          JSONB[] NOT NULL DEFAULT '{}',
    extra           JSONB   NOT NULL DEFAULT '{}',
    first_seen      TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen       TIMESTAMPTZ NOT NULL DEFAULT now(),
    status          TEXT NOT NULL DEFAULT 'active'
                    CHECK (status IN ('active','stale','archived')),
    provider        TEXT NOT NULL DEFAULT 'agent',
    last_sync_batch_id BIGINT REFERENCES asset_sync_batches(id) ON DELETE SET NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_root_domain  ON assets(domain) WHERE type = 'root_domain';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_ip           ON assets(ip)     WHERE type = 'ip';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_subdomain    ON assets(domain, COALESCE(record_type,'')) WHERE type = 'subdomain';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_app_bundle   ON assets(bundle_id) WHERE type = 'app' AND bundle_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_app_name     ON assets(app_name)  WHERE type = 'app' AND bundle_id IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_service_http ON assets(url) WHERE type = 'service' AND service_type = 'http';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_service_other
    ON assets(COALESCE(domain,''), COALESCE(ip,''), port, service_name) WHERE type = 'service' AND service_type = 'other';
CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_endpoint     ON assets(url, method) WHERE type = 'endpoint';
CREATE INDEX IF NOT EXISTS idx_av2_company      ON assets(company_id)       WHERE company_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_company_type ON assets(company_id, type) WHERE company_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_task_ids     ON assets USING GIN(task_ids);
CREATE INDEX IF NOT EXISTS idx_av2_domain       ON assets(domain)      WHERE domain IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_root_domain  ON assets(root_domain) WHERE root_domain IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_ip           ON assets(ip)          WHERE ip IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_c_segment    ON assets USING GIST(c_segment inet_ops) WHERE c_segment IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_av2_technologies ON assets USING GIN(technologies) WHERE type = 'service';
CREATE INDEX IF NOT EXISTS idx_av2_bound_domains ON assets USING GIN(bound_domains) WHERE type = 'ip';
CREATE INDEX IF NOT EXISTS idx_av2_open_ports   ON assets USING GIN(open_ports)    WHERE type = 'ip';
CREATE INDEX IF NOT EXISTS idx_av2_last_seen    ON assets(last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_av2_type_seen    ON assets(type, last_seen DESC);
ALTER TABLE assets ADD COLUMN IF NOT EXISTS company_source TEXT;
UPDATE assets SET company_source = 'explicit' WHERE company_source IS NULL;
ALTER TABLE assets ALTER COLUMN company_source SET DEFAULT 'explicit';
ALTER TABLE assets ALTER COLUMN company_source SET NOT NULL;
ALTER TABLE assets DROP CONSTRAINT IF EXISTS assets_company_source_check;
ALTER TABLE assets ADD CONSTRAINT assets_company_source_check
    CHECK (company_source IN ('explicit','scope'));
DROP TRIGGER IF EXISTS trg_av2_upd ON assets;
CREATE TRIGGER trg_av2_upd BEFORE UPDATE ON assets
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 旧库补列：first_seen 先可空，回填 last_seen 后再收紧，避免给存量行伪造“今天首次发现”。
ALTER TABLE assets ADD COLUMN IF NOT EXISTS first_seen TIMESTAMPTZ;
UPDATE assets SET first_seen = last_seen WHERE first_seen IS NULL;
ALTER TABLE assets ALTER COLUMN first_seen SET DEFAULT now();
ALTER TABLE assets ALTER COLUMN first_seen SET NOT NULL;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS status TEXT;
UPDATE assets SET status = 'active' WHERE status IS NULL;
ALTER TABLE assets ALTER COLUMN status SET DEFAULT 'active';
ALTER TABLE assets ALTER COLUMN status SET NOT NULL;
ALTER TABLE assets DROP CONSTRAINT IF EXISTS assets_status_check;
ALTER TABLE assets ADD CONSTRAINT assets_status_check CHECK (status IN ('active','stale','archived'));
ALTER TABLE assets ADD COLUMN IF NOT EXISTS provider TEXT;
UPDATE assets SET provider = 'agent' WHERE provider IS NULL OR provider = '';
ALTER TABLE assets ALTER COLUMN provider SET DEFAULT 'agent';
ALTER TABLE assets ALTER COLUMN provider SET NOT NULL;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS last_sync_batch_id BIGINT;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'assets_last_sync_batch_fk') THEN
        ALTER TABLE assets ADD CONSTRAINT assets_last_sync_batch_fk
            FOREIGN KEY (last_sync_batch_id) REFERENCES asset_sync_batches(id) ON DELETE SET NULL;
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_av2_status   ON assets(status, last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_av2_provider ON assets(provider, last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_av2_first_seen ON assets(first_seen DESC);

-- 资产来源台账：同一资产可被多个来源看到，保留每个来源的首次/最近发现与批次。
CREATE TABLE IF NOT EXISTS asset_sources (
    asset_id           BIGINT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    source             TEXT NOT NULL,
    first_seen         TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen          TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_sync_batch_id BIGINT REFERENCES asset_sync_batches(id) ON DELETE SET NULL,
    PRIMARY KEY (asset_id, source)
);
CREATE INDEX IF NOT EXISTS idx_asset_sources_source ON asset_sources(source, last_seen DESC);

-- 已有资产至少保留一条来源记录（provider 是当前来源）。
INSERT INTO asset_sources(asset_id, source, first_seen, last_seen, last_sync_batch_id)
SELECT id, provider, first_seen, last_seen, last_sync_batch_id
FROM assets WHERE provider <> ''
ON CONFLICT (asset_id, source) DO NOTHING;

-- 新资产/来源变化自动记一行来源。显式调用 RecordAssetSource 仍可补充批次号。
CREATE OR REPLACE FUNCTION record_asset_provider_source() RETURNS trigger AS $$
BEGIN
    IF NEW.provider IS NOT NULL AND NEW.provider <> '' THEN
        INSERT INTO asset_sources(asset_id, source, first_seen, last_seen, last_sync_batch_id)
        VALUES (NEW.id, NEW.provider, NEW.first_seen, NEW.last_seen, NEW.last_sync_batch_id)
        ON CONFLICT (asset_id, source) DO UPDATE SET
            last_seen = EXCLUDED.last_seen,
            last_sync_batch_id = COALESCE(EXCLUDED.last_sync_batch_id, asset_sources.last_sync_batch_id);
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_asset_source ON assets;
CREATE TRIGGER trg_asset_source AFTER INSERT OR UPDATE OF provider ON assets
    FOR EACH ROW EXECUTE FUNCTION record_asset_provider_source();

-- 按公司/战役的 LLM 预算。scope 是 soft reference：公司/战役删除后预算行保留，
-- 由读取方忽略；这样不会因为删除业务实体而连带删掉历史配置。
CREATE TABLE IF NOT EXISTS cost_budgets (
    scope_type TEXT NOT NULL CHECK (scope_type IN ('company','campaign')),
    scope_id   BIGINT NOT NULL,
    budget_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    alert_pct  INTEGER NOT NULL DEFAULT 80 CHECK (alert_pct BETWEEN 1 AND 100),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (scope_type, scope_id)
);
CREATE INDEX IF NOT EXISTS idx_cost_budgets_scope ON cost_budgets(scope_type, scope_id);

CREATE TABLE IF NOT EXISTS company_scope (
    id         BIGSERIAL PRIMARY KEY,
    company_id BIGINT NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('domain','ip','cidr','icp','keyword')),
    domain     TEXT,
    net        CIDR,
    value      TEXT,
    raw        TEXT NOT NULL,
    reason     TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_sv2_domain UNIQUE (company_id, domain),
    CONSTRAINT uq_sv2_net    UNIQUE (company_id, net),
    CONSTRAINT ck_company_scope_payload CHECK (
        (kind = 'domain' AND domain IS NOT NULL AND net IS NULL AND value IS NULL)
        OR (kind IN ('ip','cidr') AND domain IS NULL AND net IS NOT NULL AND value IS NULL)
        OR (kind IN ('icp','keyword') AND domain IS NULL AND net IS NULL AND value IS NOT NULL)
    )
);
-- Existing installations need the new text payload and expanded kind check.
ALTER TABLE company_scope ADD COLUMN IF NOT EXISTS value TEXT;
ALTER TABLE company_scope DROP CONSTRAINT IF EXISTS company_scope_kind_check;
ALTER TABLE company_scope ADD CONSTRAINT company_scope_kind_check
    CHECK (kind IN ('domain','ip','cidr','icp','keyword'));
ALTER TABLE company_scope DROP CONSTRAINT IF EXISTS ck_company_scope_payload;
ALTER TABLE company_scope ADD CONSTRAINT ck_company_scope_payload CHECK (
    (kind = 'domain' AND domain IS NOT NULL AND net IS NULL AND value IS NULL)
    OR (kind IN ('ip','cidr') AND domain IS NULL AND net IS NOT NULL AND value IS NULL)
    OR (kind IN ('icp','keyword') AND domain IS NULL AND net IS NULL AND value IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_sv2_domain  ON company_scope(domain)   WHERE kind = 'domain';
CREATE INDEX IF NOT EXISTS idx_sv2_net     ON company_scope USING GIST(net inet_ops) WHERE kind IN ('ip','cidr');
CREATE UNIQUE INDEX IF NOT EXISTS uq_sv2_value ON company_scope(company_id, kind, value) WHERE kind IN ('icp','keyword');
CREATE INDEX IF NOT EXISTS idx_sv2_icp ON company_scope(value) WHERE kind = 'icp';
CREATE INDEX IF NOT EXISTS idx_sv2_company ON company_scope(company_id);

-- =====================================================================
-- B. 推理探索层
-- =====================================================================
CREATE TABLE IF NOT EXISTS explorations (
    id          BIGSERIAL PRIMARY KEY,
    description TEXT,
    goal        TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'open'
                  CHECK (status IN ('open','achieved','failed')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- cold-digest (§2.3): per-task planner round counter — bumped once each time the
-- planner wakes and processes a round. Drives the ≥R cold-node debounce (measured in
-- this exploration's own rounds, not global node ids or wall-clock).
ALTER TABLE explorations ADD COLUMN IF NOT EXISTS round_no BIGINT NOT NULL DEFAULT 0;
ALTER TABLE explorations ADD COLUMN IF NOT EXISTS exploration_focus JSONB NOT NULL DEFAULT '{}'::jsonb;
DROP TRIGGER IF EXISTS trg_exp_upd ON explorations;
CREATE TRIGGER trg_exp_upd BEFORE UPDATE ON explorations
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS exploration_nodes (
    id             BIGSERIAL PRIMARY KEY,
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    kind           TEXT NOT NULL,
    payload        JSONB NOT NULL DEFAULT '{}',
    priority       INT  NOT NULL DEFAULT 0,
    state          TEXT NOT NULL DEFAULT 'open',
    origin         TEXT,
    owner          TEXT,
    blocked_reason TEXT,
    delete_reason  TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at   TIMESTAMPTZ,
    heartbeat_at     TIMESTAMPTZ,
    lease_expires_at TIMESTAMPTZ,
    CONSTRAINT ck_node_kind CHECK (kind IN ('begin','goal','intent','fact','hypothesis','finding','hint','digest','foothold','credential','detection','artifact','footprint','ad_object','cloud_object')),
    CONSTRAINT ck_node_state CHECK (
        (kind='begin'   AND state IN ('open')) OR
        (kind='intent'  AND state IN ('open','running','paused','waiting','done','negative','out-of-scope','blocked','exhausted','stopped','no_output','deleted','race_lost')) OR
        (kind='goal'    AND state IN ('open','met','abandoned')) OR
        (kind='fact'    AND state IN ('confirmed','dismissed','origin')) OR
        (kind='hypothesis' AND state IN ('open','supported','refuted')) OR
        (kind='finding' AND state IN ('confirmed','dismissed','ruled_out','open_proof_gap')) OR
        (kind='hint'    AND state IN ('active','consumed')) OR
        (kind='digest'  AND state IN ('active','superseded')) OR
        -- 战果：据点与凭据都只有「在手 / 掉了」两态。不设待确认、不复核——
        -- 它们的价值就在于「现在能不能用」，语义再多也只是要人维护的字段。
        (kind='foothold'   AND state IN ('active','lost')) OR
        (kind='credential' AND state IN ('active','lost')) OR
        -- 检测验证：一次进攻动作做完了，这一手有没有被检出。三态里 **unknown 必须独立存在**
        -- ——「测不到」和「没响」是两件事，合成一个会把"日志没留"读成"防御没拦"。
        (kind='detection'  AND state IN ('triggered','not_triggered','unknown')) OR
        -- 遗留物：我们留在目标上的具体对象（文件/账号/任务）。
        (kind='artifact'   AND state IN ('active','removed','unknown')) OR
        -- 目标侧痕迹（footprint）：可能留在目标上的可检出信号。
        (kind='footprint'  AND state IN ('open','unknown','accepted','cleaned','not_found')) OR
        -- AD 对象（P32）：采集回来的域内对象只有「在」这一态。不做 stale——采集是分文件的，
        -- 按缺席判过期会把整片未导的类别误标成没了（见 db/constants.go StateADActive）。
        (kind='ad_object'  AND state IN ('active')) OR
        -- 云对象（P39）：同 AD——只有「在」这一态，不做 stale（枚举是分文件的）。
        (kind='cloud_object' AND state IN ('active'))
    )
);
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS blocked_reason TEXT;
-- 意图假删除(soft delete):state='deleted' 时,delete_reason 记用户填写的删除原因。
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS delete_reason TEXT;
-- 意图语义终态(与 state 互补):worker 经 conclude_intent 声明 negative(探针确实发出且回包否定
-- 该假设)与 out-of-scope(超出授权范围);engine 收尾时若 state 将为 done 且语义非空,以语义为准。
-- blocked/exhausted 依旧由 engine 依失败原因判定——没测成永远不覆盖成 negative。
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS semantic_outcome TEXT NOT NULL DEFAULT '';
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS semantic_note    TEXT NOT NULL DEFAULT '';
-- cold-digest (§2.3/§5.3): content_version bumps on any change that could alter a
-- digest body (summary/state/confidence); cold_since_round stamps the planner round
-- a node most recently went from "has a live downstream branch" to none (NULL = hot).
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS content_version  INT    NOT NULL DEFAULT 0;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS cold_since_round BIGINT;
-- 意图租约(Cairn 式 claim/heartbeat/release):Worker 领取意图时盖章并预置到期时间,之后
-- 每个活动(LLM 回合/工具调用)续租一次——心跳即进度证据。心跳停止超过 TTL 的 running
-- 意图由任务协调器的看门狗取消(遗留 work)并回收为 open 重新领取(从既有 transcript 续跑),
-- 防止卡死/僵死的 Worker 让意图永久占位。owner 记当前领取者(work#N / chat)。
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS heartbeat_at     TIMESTAMPTZ;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS lease_expires_at TIMESTAMPTZ;
-- Route A (CLARK slim blackboard): negative knowledge / deterministic folding / branch attribution / stale tail notice.
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS is_refuted     BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS unlock_hint    TEXT    NOT NULL DEFAULT '';
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS folded_summary TEXT    NOT NULL DEFAULT '';
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS branch_root_id BIGINT;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS is_stale       BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS stale_reason   TEXT    NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_en_exp_refuted ON exploration_nodes(exploration_id, id) WHERE is_refuted = true;
CREATE INDEX IF NOT EXISTS idx_en_exp_branch  ON exploration_nodes(exploration_id, branch_root_id) WHERE branch_root_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_en_exp_stale   ON exploration_nodes(exploration_id, id) WHERE is_stale = true;
-- ck_node_kind: existing installs predate the 'digest' / 战果 / 检测 / AD kinds — recreate to allow them.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='exploration_nodes'::regclass
          AND conname='ck_node_kind'
          AND (pg_get_constraintdef(oid) NOT LIKE '%digest%'
               OR pg_get_constraintdef(oid) NOT LIKE '%foothold%'
               OR pg_get_constraintdef(oid) NOT LIKE '%detection%'
               OR pg_get_constraintdef(oid) NOT LIKE '%ad_object%'
               OR pg_get_constraintdef(oid) NOT LIKE '%artifact%'
               OR pg_get_constraintdef(oid) NOT LIKE '%footprint%'
               OR pg_get_constraintdef(oid) NOT LIKE '%cloud_object%'
               OR pg_get_constraintdef(oid) NOT LIKE '%hypothesis%')
    ) THEN
        ALTER TABLE exploration_nodes DROP CONSTRAINT ck_node_kind;
        ALTER TABLE exploration_nodes ADD CONSTRAINT ck_node_kind
            CHECK (kind IN ('begin','goal','intent','fact','hypothesis','finding','hint','digest','foothold','credential','detection','artifact','footprint','ad_object','cloud_object'));
    END IF;
END $$;
-- ck_node_state: recreate when it lacks the 'paused' (older), 'superseded' (digest rev),
-- 'deleted' (intent soft-delete rev), 'negative' (intent semantic-outcome rev),
-- 'ruled_out' (finding candidate-closure rev), 'foothold' (战果 rev), 'not_triggered' (检测 rev),
-- 'ad_object' (AD rev), 'removed' (遗留物 rev), 'cloud_object' (云对象 rev) branches,
-- 'no_output' (跑完但什么都没写回的意图 rev), 'waiting' (休眠等前置 rev),
-- or 'race_lost' (赛马落败 rev).
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='exploration_nodes'::regclass
          AND conname='ck_node_state'
          AND (pg_get_constraintdef(oid) NOT LIKE '%paused%'
               OR pg_get_constraintdef(oid) NOT LIKE '%superseded%'
               OR pg_get_constraintdef(oid) NOT LIKE '%deleted%'
               OR pg_get_constraintdef(oid) NOT LIKE '%negative%'
               OR pg_get_constraintdef(oid) NOT LIKE '%ruled_out%'
               OR pg_get_constraintdef(oid) NOT LIKE '%foothold%'
               OR pg_get_constraintdef(oid) NOT LIKE '%not_triggered%'
               OR pg_get_constraintdef(oid) NOT LIKE '%removed%'
               OR pg_get_constraintdef(oid) NOT LIKE '%ad_object%'
               OR pg_get_constraintdef(oid) NOT LIKE '%cloud_object%'
               OR pg_get_constraintdef(oid) NOT LIKE '%no_output%'
               OR pg_get_constraintdef(oid) NOT LIKE '%footprint%'
               -- waiting（休眠等前置）/ race_lost（赛马落败）是本轮新增的意图状态。
               -- race_lost 必须用全词匹配：foothold/credential 已有 'lost' 状态，'%lost%' 会误判为已包含。
               OR pg_get_constraintdef(oid) NOT LIKE '%waiting%'
               OR pg_get_constraintdef(oid) NOT LIKE '%race_lost%'
               OR pg_get_constraintdef(oid) NOT LIKE '%hypothesis%')
    ) THEN
        ALTER TABLE exploration_nodes DROP CONSTRAINT ck_node_state;
        ALTER TABLE exploration_nodes ADD CONSTRAINT ck_node_state CHECK (
            (kind='begin'   AND state IN ('open')) OR
            (kind='intent'  AND state IN ('open','running','paused','waiting','done','negative','out-of-scope','blocked','exhausted','stopped','no_output','deleted','race_lost')) OR
            (kind='goal'    AND state IN ('open','met','abandoned')) OR
            (kind='fact'    AND state IN ('confirmed','dismissed','origin')) OR
            (kind='hypothesis' AND state IN ('open','supported','refuted')) OR
            (kind='finding' AND state IN ('confirmed','dismissed','ruled_out','open_proof_gap')) OR
            (kind='hint'    AND state IN ('active','consumed')) OR
            (kind='digest'  AND state IN ('active','superseded')) OR
            (kind='foothold'   AND state IN ('active','lost')) OR
            (kind='credential' AND state IN ('active','lost')) OR
            (kind='detection'  AND state IN ('triggered','not_triggered','unknown')) OR
            (kind='artifact'   AND state IN ('active','removed','unknown')) OR
            (kind='footprint'  AND state IN ('open','unknown','accepted','cleaned','not_found')) OR
            (kind='ad_object'  AND state IN ('active')) OR
            (kind='cloud_object' AND state IN ('active'))
        );
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_expnodes_exp_kind_state_id
    ON exploration_nodes(exploration_id, kind, state, id DESC);
-- 全局战果台账：跨任务按 kind 扫战果节点（partial index 避免把 fact/intent 也塞进来）。
CREATE INDEX IF NOT EXISTS idx_expnodes_loot
    ON exploration_nodes(kind, id DESC)
    WHERE kind IN ('foothold','credential','artifact','footprint');
CREATE INDEX IF NOT EXISTS idx_expnodes_frontier_order ON exploration_nodes(exploration_id, priority DESC, id ASC)
    WHERE kind='intent' AND state='open';
-- 休眠意图（等前置）：唤醒扫描按探索过滤，通常 0-2 条。
CREATE INDEX IF NOT EXISTS idx_expnodes_waiting
    ON exploration_nodes(exploration_id)
    WHERE kind='intent' AND state='waiting';
-- 赛马反查：同探索同组的活跃意图。组由 planner 显式标注，单任务基数很小。
CREATE INDEX IF NOT EXISTS idx_expnodes_race_group
    ON exploration_nodes(exploration_id, (payload->>'race_group'))
    WHERE kind='intent' AND payload ? 'race_group';
-- 长任务海量事实检索：按 enables 能力标签与 polarity/confidence 精准过滤。
CREATE INDEX IF NOT EXISTS idx_expnodes_fact_enables
    ON exploration_nodes USING GIN ((payload->'enables'))
    WHERE kind='fact';
CREATE INDEX IF NOT EXISTS idx_expnodes_fact_pol_conf
    ON exploration_nodes(exploration_id, (payload->>'polarity'), (payload->>'confidence'), id DESC)
    WHERE kind='fact';
DROP TRIGGER IF EXISTS trg_expnodes_upd ON exploration_nodes;
CREATE TRIGGER trg_expnodes_upd BEFORE UPDATE ON exploration_nodes
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 工具执行台账（P13）：长任务（扫描/爆破/批量枚举）不再随 agent run 的 Session 结束
-- 被静默杀掉——执行进程独立进程组存活、输出落盘（绝对路径）、状态入台账；意图收尾门
-- 与租约看门狗都以本表的活跃行为准。orphaned = 服务重启后遗留（有意不计入 failed）。
-- intent_id 刻意不设外键：意图被硬删后，台账仍要保留（与 llm_usage 同理）。
CREATE TABLE IF NOT EXISTS tool_executions (
    id           BIGSERIAL PRIMARY KEY,
    task_id      TEXT NOT NULL DEFAULT '',
    intent_id    BIGINT,
    worker       TEXT NOT NULL DEFAULT '',
    tool         TEXT NOT NULL DEFAULT '',
    command      TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'queued'
                 CHECK (status IN ('queued','running','completed','failed','cancelled','hard_timeout','orphaned')),
    exit_code    INTEGER,
    output_path  TEXT NOT NULL DEFAULT '',
    output_bytes BIGINT NOT NULL DEFAULT 0,
    partial_tail TEXT NOT NULL DEFAULT '',
    cancel_note  TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT '',
    started_at   TIMESTAMPTZ,
    ended_at     TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE tool_executions ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '';
ALTER TABLE tool_executions ADD COLUMN IF NOT EXISTS output_sha256 TEXT NOT NULL DEFAULT '';
-- P24 资源限额快照：这次执行**请求了**哪些限额、哪些**真的生效**（本机 sh 不支持某项时
-- 如实记 applied=false，不静默当成"已限住"）。人/模型据此判断"命令失败是不是撞了限额"。
ALTER TABLE tool_executions ADD COLUMN IF NOT EXISTS limits JSONB NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS idx_tool_exec_intent  ON tool_executions(intent_id, status);
-- 保留清理按 created_at 扫过期行（台账刻意跨任务保留，但没有回收路径会无限增长）。
CREATE INDEX IF NOT EXISTS idx_tool_exec_created ON tool_executions(created_at);
CREATE INDEX IF NOT EXISTS idx_tool_exec_task    ON tool_executions(task_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_tool_exec_active  ON tool_executions(status) WHERE status IN ('queued','running');
DROP TRIGGER IF EXISTS trg_tool_exec_upd ON tool_executions;
CREATE TRIGGER trg_tool_exec_upd BEFORE UPDATE ON tool_executions
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS exploration_edges (
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    src_id         BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    dst_id         BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    rel            TEXT NOT NULL,
    -- attrs 挂边上的附加语义。目前只有 AD 的 can 边用：{"rights":["GenericAll","DCSync"]}。
    -- 做成列而不是把权限名编进 rel，是因为权限名是开放集合——每加一个就动 CHECK 不可接受。
    attrs          JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (exploration_id, src_id, rel, dst_id),
    CONSTRAINT ck_edge_noself CHECK (src_id <> dst_id),
    CONSTRAINT ck_edge_rel CHECK (rel IN ('spawns','derived_from','yields','proves','covers','uses',
                                          'member_of','admin_to','session_on','can','depends_on','reaches','leaves','contradicts','supersedes','supports','refutes'))
);
ALTER TABLE exploration_edges ADD COLUMN IF NOT EXISTS attrs JSONB NOT NULL DEFAULT '{}'::jsonb;
CREATE INDEX IF NOT EXISTS idx_expedges_src ON exploration_edges(src_id, rel);
CREATE INDEX IF NOT EXISTS idx_expedges_dst ON exploration_edges(dst_id, rel);
-- 图体检与依赖解析都按 (exploration_id, rel) 过滤；复合索引同时覆盖前缀查找。
CREATE INDEX IF NOT EXISTS idx_expedges_exp_rel_dst ON exploration_edges(exploration_id, rel, dst_id);

-- 目标前置关系：goal_id 是后置目标，prerequisite_goal_id 是它依赖的目标。
-- 用独立表而不是 exploration_edges.depends_on，因为 graph_audit 把非 intent 的
-- depends_on 目标标成 dependency_not_intent；目标前置不是意图依赖。
CREATE TABLE IF NOT EXISTS goal_prerequisites (
    exploration_id      BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    goal_id             BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    prerequisite_goal_id BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (exploration_id, goal_id, prerequisite_goal_id),
    CHECK (goal_id <> prerequisite_goal_id)
);
CREATE INDEX IF NOT EXISTS idx_goal_prereq_goal ON goal_prerequisites(exploration_id, goal_id);
CREATE INDEX IF NOT EXISTS idx_goal_prereq_dst ON goal_prerequisites(exploration_id, prerequisite_goal_id);

-- 探索充分性豁免：收官审计与探索台账共用。
-- 为什么不用 fact 承载：事实会被 recent_facts / unconsumed_facts / 证据门 / 覆盖矩阵的
-- 事实计数当成"结论"消费，豁免会诱导规划者去处理自己刚写的东西。一张小表最干净。
-- scope=coverage 时 asset_id/risk_area 为空表示"该维度全放行"；其余 scope 只用 scope+reason。
CREATE TABLE IF NOT EXISTS completion_waivers (
    id             BIGSERIAL PRIMARY KEY,
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    scope          TEXT NOT NULL CHECK (scope IN ('coverage','chains','proof_gaps','leads')),
    asset_id       BIGINT,
    risk_area      TEXT,
    reason         TEXT NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_completion_waivers_exp ON completion_waivers(exploration_id, scope);
-- 目标初始态不再连任务根。旧版本创建 goal 时会写 origin fact --spawns--> goal，
-- 图上看起来像「起点直接连目标」，把未完成的进度画成了已完成。新代码不再写这条边；
-- 这里清理旧库已有的初始边（幂等；之后每次启动匹配 0 行）。达成目标时仍由
-- prove_goal 写 evidence --proves--> goal。
DELETE FROM exploration_edges e
USING exploration_nodes s, exploration_nodes d
WHERE e.src_id = s.id AND e.dst_id = d.id
  AND e.rel = 'spawns'
  AND s.kind = 'fact' AND s.state = 'origin'
  AND d.kind = 'goal';
-- cold-digest (§1): the 'covers' relation (digest→member) postdates shipped installs,
-- whose rel CHECK is an inline auto-named constraint. Find and recreate it as ck_edge_rel.
-- 战果层（P27）又加了 'uses'、AD 层（P32）加了 member_of/admin_to/session_on/can，探针同样要能识别出来。
DO $$
DECLARE cname text;
BEGIN
    SELECT conname INTO cname FROM pg_constraint
     WHERE conrelid='exploration_edges'::regclass AND contype='c'
       AND pg_get_constraintdef(oid) LIKE '%rel%'
       AND (pg_get_constraintdef(oid) NOT LIKE '%covers%'
            OR pg_get_constraintdef(oid) NOT LIKE '%uses%'
            OR pg_get_constraintdef(oid) NOT LIKE '%member_of%'
            OR pg_get_constraintdef(oid) NOT LIKE '%depends_on%'
            OR pg_get_constraintdef(oid) NOT LIKE '%reaches%'
            OR pg_get_constraintdef(oid) NOT LIKE '%leaves%'
            OR pg_get_constraintdef(oid) NOT LIKE '%contradicts%'
            OR pg_get_constraintdef(oid) NOT LIKE '%supersedes%'
            OR pg_get_constraintdef(oid) NOT LIKE '%supports%'
            OR pg_get_constraintdef(oid) NOT LIKE '%refutes%');
    IF cname IS NOT NULL THEN
        EXECUTE 'ALTER TABLE exploration_edges DROP CONSTRAINT '||quote_ident(cname);
        ALTER TABLE exploration_edges ADD CONSTRAINT ck_edge_rel
            CHECK (rel IN ('spawns','derived_from','yields','proves','covers','uses',
                           'member_of','admin_to','session_on','can','depends_on','reaches','leaves','contradicts','supersedes','supports','refutes'));
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS exploration_anchors (
    node_id   BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    asset_id  BIGINT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    PRIMARY KEY (node_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_anchor_asset ON exploration_anchors(asset_id);

-- task_constraints: operator-authored operation constraints (allow/deny) for a task.
-- Extracted by the goals decomposer at round 0 (from goal/description), editable at
-- runtime by the main agent + 总览「约束管理」. Injected into the planner/worker system
-- prompt each round (config-gated) to keep exploration within the operator's boundary.
CREATE TABLE IF NOT EXISTS task_constraints (
    id             BIGSERIAL PRIMARY KEY,
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    kind           TEXT NOT NULL CHECK (kind IN ('allow','deny')),
    text           TEXT NOT NULL,
    origin         TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_task_constraints_exp ON task_constraints(exploration_id);

CREATE TABLE IF NOT EXISTS activity (
    id                 BIGSERIAL PRIMARY KEY,
    exploration_id     BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    node_id            BIGINT REFERENCES exploration_nodes(id) ON DELETE SET NULL,
    worker             TEXT,
    kind               TEXT,
    tool               TEXT,
    tool_use_id        TEXT,
    is_error           BOOLEAN NOT NULL DEFAULT false,
    summary            TEXT,
    detail             TEXT,
    metadata           JSONB NOT NULL DEFAULT '{}',
    input_tokens       INTEGER,
    output_tokens      INTEGER,
    cache_read_tokens  INTEGER,
    cache_write_tokens INTEGER,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE activity ADD COLUMN IF NOT EXISTS metadata JSONB NOT NULL DEFAULT '{}';
-- main_seg segments the main-agent session into resettable conversations: a new
-- main session bumps the segment so its transcript + activity start clean while the
-- task's graph/assets/goal are untouched. NULL == legacy rows == segment 0 (the
-- original session). Only worker='mainagent' rows carry it.
ALTER TABLE activity ADD COLUMN IF NOT EXISTS main_seg INTEGER;
-- worker 槽位号（1..N）。NULL = 升级前旧行；新行必须显式写入。
-- 人工消息/续跑的 activity.worker 是 user/chat，无法从 worker 名推断槽位，
-- 所以必须单独落列，供槽位会话历史/SSE 分桶。
ALTER TABLE activity ADD COLUMN IF NOT EXISTS slot_no INTEGER;
CREATE INDEX IF NOT EXISTS idx_act_slot ON activity(exploration_id, slot_no, id)
    WHERE slot_no IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_act_node  ON activity(exploration_id, node_id, id);
CREATE INDEX IF NOT EXISTS idx_act_since ON activity(exploration_id, id);
CREATE INDEX IF NOT EXISTS idx_act_tool_call ON activity(exploration_id, tool_use_id, id)
  WHERE kind IN ('tool_use', 'tool_result');
-- 全局命令视图按 tool_use_id 配对结果；前导 exploration_id 的索引在跨任务查询下用不上。
CREATE INDEX IF NOT EXISTS idx_act_tool_result_id ON activity(tool_use_id) WHERE kind = 'tool_result';
-- Main/Plan history pages filter by worker (both carry NULL node_id, so idx_act_node
-- can't distinguish them); this covers reverse pagination of those sessions.
CREATE INDEX IF NOT EXISTS idx_act_worker ON activity(exploration_id, worker, id);
-- Main-session pages filter by segment on top of worker='mainagent'; this partial
-- index covers reverse pagination within one segment.
CREATE INDEX IF NOT EXISTS idx_act_main_seg ON activity(exploration_id, main_seg, id)
    WHERE worker='mainagent';
-- Task-list polls aggregate result usage and find the latest event repeatedly.
-- Cover the token columns for index-only aggregation and the timestamp order for
-- per-exploration latest-activity lookups.
CREATE INDEX IF NOT EXISTS idx_act_result_usage ON activity(exploration_id)
    INCLUDE (input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
    WHERE kind='result';
CREATE INDEX IF NOT EXISTS idx_act_latest ON activity(exploration_id, created_at DESC);
-- 数据保留（按时间清理）要的是**全局**按 created_at 的扫描。上面那些索引前导列都是
-- exploration_id，对这个查询用不上——没有本索引时每次清理都是全表扫。
CREATE INDEX IF NOT EXISTS idx_act_created ON activity(created_at);

-- main_sessions records the resettable main-agent conversation segments of a task.
-- Segment 0 (the original session) is implicit and never stored; this table holds
-- only the extra segments created by "新建会话" (seq >= 1). The current segment is
-- MAX(seq) or 0. Each segment gets its own transcript file + activity slice; the
-- task's exploration graph/assets/goal are shared and never reset.
CREATE TABLE IF NOT EXISTS main_sessions (
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    seq            INTEGER NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (exploration_id, seq)
);

-- =====================================================================
-- C. LLM profiles
-- =====================================================================
CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS llm_profiles (
    id               BIGSERIAL PRIMARY KEY,
    name             TEXT NOT NULL UNIQUE,
    format           TEXT NOT NULL CHECK (format IN ('openai','anthropic','openai-responses')),
    base_url         TEXT,
    proxy            TEXT,
    model            TEXT NOT NULL,
    api_key          TEXT,
    api_key_hint     TEXT,
    rate_per_second  DOUBLE PRECISION NOT NULL DEFAULT 0,
    rate_per_minute  DOUBLE PRECISION NOT NULL DEFAULT 0,
    context_window_k INTEGER NOT NULL DEFAULT 0,
    -- 思考参数拆成独立字段：thinking_type=思考开关(''/disabled/enabled/adaptive)，
    -- thinking_budget_tokens=anthropic enabled 时的可选预算(>0 发送)，
    -- reasoning_effort=思考强度(''/none/minimal/low/medium/high/xhigh/max)，互不牵连。
    reasoning_effort       TEXT NOT NULL DEFAULT '',
    thinking_type          TEXT NOT NULL DEFAULT '',
    thinking_budget_tokens INTEGER NOT NULL DEFAULT 0,
    is_default       BOOLEAN NOT NULL DEFAULT false,
    -- 轮询(故障转移)参数，见 docs/LLM轮询设计.md：
    --   priority     顺位，越大越先被选中；激活配置(is_default)永远排链首，与本值无关。
    --   pool_exclude true=不作为故障转移目标(仍可被 agent/任务显式绑定使用)。
    priority         INTEGER NOT NULL DEFAULT 0,
    pool_exclude     BOOLEAN NOT NULL DEFAULT false,
    -- streaming=true(默认)走流式 SSE；false 走真·非流式(stream:false，一次性 JSON)。
    streaming        BOOLEAN NOT NULL DEFAULT true,
    -- 单次回复的输出上限(token)。0=不发送该字段，由服务端默认值决定——保持既有行为。
    -- 与 context_window_k(模型总容量，仅本地用于压缩阈值)是两回事：本值会随请求发出。
    max_tokens       INTEGER NOT NULL DEFAULT 0,
    -- 输出上限用哪个请求字段名，仅对 format='openai' 生效：
    --   ''                      = max_tokens(默认，兼容绝大多数网关)
    --   'max_completion_tokens' = 新字段；OpenAI 推理模型(o 系列/GPT-5)只认它，
    --                             发 max_tokens 会被 unsupported_parameter 拒绝。
    -- anthropic(max_tokens 必填)与 openai-responses(max_output_tokens)自带字段名，不受此值影响。
    max_tokens_field TEXT NOT NULL DEFAULT '',
    -- 自定义会话头：非空时每次请求带一个该名字的 HTTP 头，头值=当前运行的 session id
    -- (chat 会话/worker 意图)。用于某些按 session-id 头做提示缓存/粘性路由的网关。''=不发送。
    session_header_key TEXT NOT NULL DEFAULT '',
    -- 自定义请求头（JSON 对象，如 {"User-Agent":"...","X-Foo":"bar"}）。每次请求
    -- 原样附加；用于中转站按客户端 UA/自定义头做白名单或路由的场景。
    custom_headers    JSONB NOT NULL DEFAULT '{}'::jsonb,
    -- Anthropic 兼容与滚动缓存断点开关（仅 format='anthropic' 生效）：
    input_tokens_includes_cache BOOLEAN NOT NULL DEFAULT false,
    preserve_thinking_blocks    BOOLEAN NOT NULL DEFAULT false,
    cache_breakpoints           TEXT    NOT NULL DEFAULT '',
    -- 重试覆盖：次数 0=用全局默认/-1=关闭/>0=该值；间隔 0=用默认指数退避/>0=固定毫秒。
    -- 三组分别对应建连重试、空响应重试、同 provider 安全窗口重试，详见下方 ALTER 处注释。
    retry_connect_attempts    INTEGER NOT NULL DEFAULT 0,
    retry_connect_interval_ms INTEGER NOT NULL DEFAULT 0,
    retry_empty_attempts      INTEGER NOT NULL DEFAULT 0,
    retry_empty_interval_ms   INTEGER NOT NULL DEFAULT 0,
    retry_stream_attempts     INTEGER NOT NULL DEFAULT 0,
    retry_stream_interval_ms  INTEGER NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_llm_one_default ON llm_profiles(is_default) WHERE is_default;
DROP TRIGGER IF EXISTS trg_llm_upd ON llm_profiles;
CREATE TRIGGER trg_llm_upd BEFORE UPDATE ON llm_profiles
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
-- 轮询顺位/排除标记；补旧库。默认 0 / false = 全部配置都参与轮询。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS priority     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS pool_exclude BOOLEAN NOT NULL DEFAULT false;
-- 流式开关；补旧库。默认 true = 保持既有的流式行为，旧配置无感升级。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS streaming    BOOLEAN NOT NULL DEFAULT true;
-- 放开 format 约束以容纳 openai-responses(OpenAI Responses API)；补旧库。
-- 每次启动执行,幂等:先删旧 CHECK 再建含三值的新 CHECK。
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_format_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_format_check
    CHECK (format IN ('openai','anthropic','openai-responses'));

-- 输出上限及其字段名；补旧库。默认 0 / '' = 不发送上限、沿用 max_tokens 字段名，
-- 旧配置行为完全不变。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS max_tokens       INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS max_tokens_field TEXT    NOT NULL DEFAULT '';
-- 同 format：先删再建，保证每次启动幂等。
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_max_tokens_field_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_max_tokens_field_check
    CHECK (max_tokens_field IN ('','max_completion_tokens'));
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_max_tokens_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_max_tokens_check
    CHECK (max_tokens >= 0);
-- 自定义会话头名；补旧库。默认 '' = 不发送，旧配置行为不变。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS session_header_key TEXT NOT NULL DEFAULT '';
-- 自定义请求头；补旧库。默认空对象 = 不附加任何头，旧配置行为不变。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS custom_headers JSONB NOT NULL DEFAULT '{}'::jsonb;
-- Anthropic KV 缓存兼容与滚动断点字段；补旧库。默认 false / false / '' 保持旧行为。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS input_tokens_includes_cache BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS preserve_thinking_blocks    BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS cache_breakpoints           TEXT    NOT NULL DEFAULT '';
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_cache_breakpoints_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_cache_breakpoints_check
    CHECK (cache_breakpoints IN ('','rolling','system'));
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS cache_ttl              TEXT NOT NULL DEFAULT '';
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_cache_ttl_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_cache_ttl_check
    CHECK (cache_ttl IN ('','5m','1h'));
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS prompt_cache_retention TEXT NOT NULL DEFAULT '';
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_prompt_cache_retention_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_prompt_cache_retention_check
    CHECK (prompt_cache_retention IN ('','in_memory','24h'));

-- 单配置的重试覆盖（见 docs/LLM重试设计.md）。三组各自一对「次数 + 固定间隔」，
-- 语义统一：次数 0=沿用全局默认、-1=关闭该层重试、>0=用该值；间隔 0=沿用该层的
-- 默认指数退避、>0=改用这个固定毫秒数。全部默认 0，所以旧库/旧配置行为不变。
--   connect = 建连重试（SDK doStream：连接重置/超时/429/5xx，流开始前）
--   empty   = 空响应重试（SDK：完成但没有任何 content block，仅 openai 格式）
--   stream  = 同 provider 安全窗口重试（本项目 task_llm：未交付输出前的断流重放）
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_connect_attempts    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_connect_interval_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_empty_attempts      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_empty_interval_ms   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_stream_attempts     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS retry_stream_interval_ms  INTEGER NOT NULL DEFAULT 0;
-- 同 format：先删再建，保证每次启动幂等。次数下限 -1(关闭)，间隔不能为负。
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_retry_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_retry_check CHECK (
    retry_connect_attempts >= -1 AND retry_empty_attempts >= -1 AND retry_stream_attempts >= -1
    AND retry_connect_interval_ms >= 0 AND retry_empty_interval_ms >= 0 AND retry_stream_interval_ms >= 0);

-- 思考开关字段 thinking_type，从旧的单一 reasoning_effort 语义一次性拆分而来。
-- schema.sql 每次启动都执行，故迁移必须只跑一次：仅当该列尚不存在时才回填，
-- 否则每次启动都会把用户后来手动设的组合覆盖回去。旧 reasoning_effort 语义：
--   'off'                    → 显式关闭  → thinking_type='disabled'，强度清空
--   'low/medium/high/max'    → 开启+强度 → thinking_type='enabled'，强度保留
--   ''                       → 不发送    → 两者皆空(默认)
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_name = 'llm_profiles' AND column_name = 'thinking_type'
    ) THEN
        ALTER TABLE llm_profiles ADD COLUMN thinking_type TEXT NOT NULL DEFAULT '';
        UPDATE llm_profiles SET thinking_type = 'enabled'
            WHERE reasoning_effort IN ('low','medium','high','max');
        UPDATE llm_profiles SET thinking_type = 'disabled', reasoning_effort = ''
            WHERE reasoning_effort = 'off';
    END IF;
END $$;
-- 思考预算与合法枚举约束；幂等重建。在建约束前先把可能残留的旧哨兵 'off' 收敛掉。
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS thinking_budget_tokens INTEGER NOT NULL DEFAULT 0;
UPDATE llm_profiles SET thinking_type = 'disabled', reasoning_effort = '' WHERE reasoning_effort = 'off';
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_thinking_type_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_thinking_type_check
    CHECK (thinking_type IN ('','disabled','enabled','adaptive'));
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_reasoning_effort_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_reasoning_effort_check
    CHECK (reasoning_effort IN ('','none','minimal','low','medium','high','xhigh','max'));
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_thinking_budget_tokens_check;
ALTER TABLE llm_profiles ADD  CONSTRAINT llm_profiles_thinking_budget_tokens_check
    CHECK (thinking_budget_tokens >= 0);
-- Route A: model tier guard ('flagship' | 'fast' | 'verify') so Planner never downgrades to a fast model on failover.
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS model_tier TEXT NOT NULL DEFAULT 'flagship';

-- LLM 轮询熔断状态：某个配置连续失败(余额不足/key 失效/限流)后进入冷却，冷却期内
-- 轮询直接跳过它。内存态为准，这里落库只为重启后不丢冷却窗口——加载时只取尚未
-- 到期的行(open_until > now)，已到期的自然回到"正常"，等下一次调用半开试探。
CREATE TABLE IF NOT EXISTS llm_profile_health (
    profile_id  BIGINT PRIMARY KEY REFERENCES llm_profiles(id) ON DELETE CASCADE,
    fails       INTEGER NOT NULL DEFAULT 0,  -- 当前连续失败次数(成功即清零)
    trips       INTEGER NOT NULL DEFAULT 0,  -- 累计熔断次数,用于冷却时间指数退避
    open_until  TIMESTAMPTZ,                 -- 冷却截止;NULL/过期 = 未熔断
    last_error  TEXT NOT NULL DEFAULT '',
    last_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- =====================================================================
-- D. 任务层
-- =====================================================================
-- Global task categories are intentionally independent from task templates.
-- Deleting a category only moves its tasks back to the uncategorized bucket.
CREATE TABLE IF NOT EXISTS task_categories (
    id         BIGSERIAL PRIMARY KEY,
    name       TEXT NOT NULL,
    nkey       TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_task_categories_name ON task_categories(name, id);

ALTER TABLE task_categories ADD COLUMN IF NOT EXISTS seed_first_intent BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE task_categories ADD COLUMN IF NOT EXISTS default_coverage_enabled BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE task_categories ADD COLUMN IF NOT EXISTS default_task_mode TEXT NOT NULL DEFAULT 'coverage';
DROP TRIGGER IF EXISTS trg_task_categories_upd ON task_categories;
CREATE TRIGGER trg_task_categories_upd BEFORE UPDATE ON task_categories
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 战役：任务之上的一层。真实红队作业的单位不是「一个任务」，而是「一次作业」——
-- 一个客户、若干目标、一份交付物。此前代码里 engagement 就是 task 的同义词
-- （见 server/manager.go 的注释），跨目标作业只能靠人自己记住哪几个任务是一起的。
--
-- 刻意保持很薄：这里只做**归属与聚合**，不做编排（依赖、顺序、调度仍在任务层）。
-- 一个任务至多属于一个战役（0/1，可为空），因为「同一个任务算不算两次作业的一部分」
-- 是个没有答案的问题，允许 N:N 只会让人纠结。
CREATE TABLE IF NOT EXISTS campaigns (
    id         BIGSERIAL PRIMARY KEY,
    name       TEXT NOT NULL,
    nkey       TEXT NOT NULL UNIQUE,
    company_id BIGINT REFERENCES companies(id) ON DELETE SET NULL,
    note       TEXT NOT NULL DEFAULT '',
    credential_attempt_budget INTEGER NOT NULL DEFAULT -1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
DROP TRIGGER IF EXISTS trg_campaigns_upd ON campaigns;
CREATE TRIGGER trg_campaigns_upd BEFORE UPDATE ON campaigns
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS tasks (
    id             BIGSERIAL PRIMARY KEY,
    name           TEXT NOT NULL DEFAULT '',
    category_id    BIGINT REFERENCES task_categories(id) ON DELETE SET NULL,
    description    TEXT NOT NULL,
    goal           TEXT NOT NULL,
    exploration_id BIGINT NOT NULL UNIQUE
                     REFERENCES explorations(id) ON DELETE RESTRICT,
    status         TEXT NOT NULL DEFAULT 'created'
                     CHECK (status IN ('created','running','paused','done','failed','timeout','policy_blocked')),
    paused         BOOLEAN NOT NULL DEFAULT false,
    pause_reason   TEXT NOT NULL DEFAULT '',
    queued         BOOLEAN NOT NULL DEFAULT false,
    queued_at      TIMESTAMPTZ,
    queue_mode     TEXT NOT NULL DEFAULT '',
    -- 任务当前独占的出口组。非空只代表运行态租约；暂停/排队/终态会被清空，
    -- 让出节点池名额（重启后据此恢复任务与组的绑定）。
    egress_group   TEXT NOT NULL DEFAULT '',
    llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    active_llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    llm_chain_revision BIGINT NOT NULL DEFAULT 0,
    company_id     BIGINT REFERENCES companies(id) ON DELETE SET NULL,
    parent_ref     TEXT,
    timeout_seconds INTEGER NOT NULL DEFAULT 0,
    plan_heartbeat_seconds INTEGER NOT NULL DEFAULT 300,
    coverage_enabled BOOLEAN NOT NULL DEFAULT true,
    exploration_mode TEXT NOT NULL DEFAULT 'balanced',
    loot_exec_enabled BOOLEAN NOT NULL DEFAULT false,
    credential_attempt_budget INTEGER NOT NULL DEFAULT -1,
    pinned_at      TIMESTAMPTZ,
    first_run_at   TIMESTAMPTZ,
    deadline_at    TIMESTAMPTZ,
    archived_at    TIMESTAMPTZ,
    deleted_at     TIMESTAMPTZ,
    completed_at   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 实际运行时长分段记账：暂停/排队时间不计入。run_segment_started_at 非空表示
-- 当前有一段正在计时，收尾时折进 active_run_seconds（见 db/tasks.go 的三个函数）。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS active_run_seconds BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS run_segment_started_at TIMESTAMPTZ;
-- 每任务并发覆盖（0 = 跟随全局 workers）与任务备注。并发覆盖只在任务**首次启动**
-- 固化进 task_worker_slots，之后改这个值不影响已在跑的槽位。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS worker_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS remark TEXT NOT NULL DEFAULT '';
-- 暂停原因：任务页在「会话/总览」上方显示，说明为什么停下（用户/编排/预算/规划穷尽）。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS pause_reason TEXT NOT NULL DEFAULT '';
-- 探索模式：balanced=现有行为；divergent=覆盖度仅参考、完整态势、no_output 可续派。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS exploration_mode TEXT NOT NULL DEFAULT 'balanced';
-- 后渗透执行：任务级显式 opt-in；默认关，开启后仍受 RoE/时间窗/停机/拦截/审批。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS loot_exec_enabled BOOLEAN NOT NULL DEFAULT false;
-- 凭据尝试预算/30分钟：-1=继承全局，0=不限，>0=本任务窗口内允许次数。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS credential_attempt_budget INTEGER NOT NULL DEFAULT -1;
-- 移动 APP 安全测试维度（默认 standard，移动任务为 mobile）。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS app_mode TEXT NOT NULL DEFAULT 'standard';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS app_platform TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS app_package_name TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS app_sample_paths JSONB NOT NULL DEFAULT '[]';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS app_manifest_json JSONB NOT NULL DEFAULT '{}';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS mobile_device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS mobile_proxy_mode TEXT NOT NULL DEFAULT 'usb_reverse';
-- Route A: task_mode ('coverage' | 'reachability') and immutable top-level goal_oracles for Tier-0 deterministic verification.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS task_mode    TEXT  NOT NULL DEFAULT 'coverage';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS goal_oracles JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS mobile_devices (
    id               TEXT PRIMARY KEY,
    serial           TEXT NOT NULL UNIQUE,
    platform         TEXT NOT NULL DEFAULT 'android',
    connection_type  TEXT NOT NULL DEFAULT 'usb',
    endpoint         TEXT NOT NULL DEFAULT '',
    model            TEXT NOT NULL DEFAULT '',
    os_version       TEXT NOT NULL DEFAULT '',
    api_level        INTEGER NOT NULL DEFAULT 0,
    abi              TEXT NOT NULL DEFAULT '',
    rooted           BOOLEAN NOT NULL DEFAULT false,
    root_method      TEXT NOT NULL DEFAULT '',
    system_ca_status TEXT NOT NULL DEFAULT 'none',
    frida_server     TEXT NOT NULL DEFAULT 'missing',
    proxy_mode       TEXT NOT NULL DEFAULT 'none',
    bound_task_id    BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    last_seen_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_mobile_devices_bound_task ON mobile_devices(bound_task_id) WHERE bound_task_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_mobile_devices_upd ON mobile_devices;
CREATE TRIGGER trg_mobile_devices_upd BEFORE UPDATE ON mobile_devices
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
CREATE INDEX IF NOT EXISTS idx_tasks_alive  ON tasks(created_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status)          WHERE deleted_at IS NULL;
-- 任务首次启动时固定 worker 槽位数；后续 intent 在这些槽位内复用会话。
-- 独立小表避免改 tasks 宽表的扫描；任务删除级联。
CREATE TABLE IF NOT EXISTS task_worker_slots (
    task_id    BIGINT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    slots      INT NOT NULL CHECK (slots > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 规划者的跨进程战略状态：TodoWrite 清单与上一轮结论摘要。
-- 热会话/Planner 对象只在进程内有效；重启后靠它恢复串行链与等待理由，
-- 不把便签写成事实，也不复制探索图。
CREATE TABLE IF NOT EXISTS task_planner_state (
    task_id         BIGINT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    todos           JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_round_note TEXT NOT NULL DEFAULT '',
    context_seg     INTEGER NOT NULL DEFAULT 0,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE task_planner_state ADD COLUMN IF NOT EXISTS context_seg INTEGER NOT NULL DEFAULT 0;

-- 任务所属战役（0/1，可为空）。删战役只解绑任务、不删任务——任务是被归档与交付的单位，
-- 不该因为"把作业归错了组"而消失。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS campaign_id BIGINT REFERENCES campaigns(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_campaign ON tasks(campaign_id) WHERE campaign_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_tasks_upd ON tasks;
CREATE TRIGGER trg_tasks_upd BEFORE UPDATE ON tasks
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
-- planner 心跳触发间隔(秒);补旧库。默认 300s(5min)。见 docs/planner-trigger-impl-plan.md
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS plan_heartbeat_seconds INTEGER NOT NULL DEFAULT 300;
-- 并发上限挂起态;补旧库。true=因并发上限排队、等待空位自动启动。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS queued BOOLEAN NOT NULL DEFAULT false;
-- 资产覆盖度功能开关;补旧库。true(默认)=计算/展示测试覆盖度、自动累积测试范围、
-- 给 agent 开放 add_task_scope/list_untested_assets;false=全部关闭(见 task_scope.go)。
-- 存量任务默认 true 保持原行为;company 关联(task_scope kind=company)不受此开关影响。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS coverage_enabled BOOLEAN NOT NULL DEFAULT true;
-- queued_at makes admission FIFO reflect the actual enqueue order rather than the
-- task creation order. queue_mode distinguishes first bootstrap from resuming an
-- exploration that already owns goals/history.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS queued_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS queue_mode TEXT NOT NULL DEFAULT '';
-- 任务出口组租约（见 server/clash.go）。旧库补列；空串 = 未占用节点池名额。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS egress_group TEXT NOT NULL DEFAULT '';
-- 可选的任务名称;补旧库。空串=未命名,前端展示时回退到描述。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS name TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS category_id BIGINT REFERENCES task_categories(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS pinned_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS active_llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS llm_chain_revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_tasks_category ON tasks(category_id, created_at DESC)
    WHERE deleted_at IS NULL AND category_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_pinned ON tasks(pinned_at DESC)
    WHERE deleted_at IS NULL AND pinned_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_archived ON tasks(archived_at DESC)
    WHERE archived_at IS NOT NULL;

-- Cold task archives retain only compact metadata in PostgreSQL. The complete
-- task payload lives in a versioned .tar.zst package under data/archives/tasks.
-- task_id stays unique so an operation can be retried safely after a restart.
CREATE TABLE IF NOT EXISTS task_archives (
    id                         BIGSERIAL PRIMARY KEY,
    task_id                    BIGINT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    state                      TEXT NOT NULL DEFAULT 'archive_queued' CHECK (state IN (
                                   'archive_queued','archiving','archive_failed','ready',
                                   'restore_queued','restoring','restore_failed',
                                   'delete_queued','deleting','delete_failed'
                               )),
    phase                      TEXT NOT NULL DEFAULT 'queued',
    progress                   INTEGER NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    error                      TEXT NOT NULL DEFAULT '',
    warnings                   JSONB NOT NULL DEFAULT '[]',
    format_version             INTEGER NOT NULL DEFAULT 2,
    archive_path               TEXT NOT NULL DEFAULT '',
    sha256                     TEXT NOT NULL DEFAULT '',
    original_size              BIGINT NOT NULL DEFAULT 0,
    compressed_size            BIGINT NOT NULL DEFAULT 0,
    task_name                  TEXT NOT NULL DEFAULT '',
    task_description           TEXT NOT NULL DEFAULT '',
    task_goal                  TEXT NOT NULL DEFAULT '',
    original_status            TEXT NOT NULL DEFAULT '',
    category_id_snapshot       BIGINT,
    category_name_snapshot     TEXT NOT NULL DEFAULT '',
    source_task_ids            BIGINT[] NOT NULL DEFAULT '{}',
    remaining_timeout_seconds  BIGINT NOT NULL DEFAULT 0,
    data_counts                JSONB NOT NULL DEFAULT '{}',
    aggregate_stats            JSONB NOT NULL DEFAULT '{}',
    archived_at                TIMESTAMPTZ,
    requested_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at                 TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                 TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE task_archives ALTER COLUMN format_version SET DEFAULT 2;
CREATE INDEX IF NOT EXISTS idx_task_archives_state ON task_archives(state, requested_at, id);
CREATE INDEX IF NOT EXISTS idx_task_archives_archived ON task_archives(archived_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_task_archives_sources ON task_archives USING GIN(source_task_ids);
DROP TRIGGER IF EXISTS trg_task_archives_upd ON task_archives;
CREATE TRIGGER trg_task_archives_upd BEFORE UPDATE ON task_archives
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Reusable task description/goal presets. nkey is the normalized, case-insensitive
-- identity used to reject visually equivalent duplicate names.
CREATE TABLE IF NOT EXISTS task_templates (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL,
    nkey        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL,
    goal        TEXT NOT NULL,
    -- 预设的任务分类；分类删除时置空（与 tasks.category_id 一致，不阻断）。
    category_id     BIGINT REFERENCES task_categories(id) ON DELETE SET NULL,
    -- 预设的任务级拦截/允许规则快照(AssetInterceptRuleInput 数组)；应用模板时灌进新任务。
    intercept_rules JSONB NOT NULL DEFAULT '[]',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 补旧库(已发版,加列带 IF NOT EXISTS)。
ALTER TABLE task_templates ADD COLUMN IF NOT EXISTS category_id BIGINT REFERENCES task_categories(id) ON DELETE SET NULL;
ALTER TABLE task_templates ADD COLUMN IF NOT EXISTS intercept_rules JSONB NOT NULL DEFAULT '[]';
CREATE INDEX IF NOT EXISTS idx_task_templates_updated ON task_templates(updated_at DESC, id DESC);
DROP TRIGGER IF EXISTS trg_task_templates_upd ON task_templates;
CREATE TRIGGER trg_task_templates_upd BEFORE UPDATE ON task_templates
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Direct, read-only task context inheritance. Relations are intentionally not
-- recursive: a task sees only the source tasks explicitly chosen at creation.
CREATE TABLE IF NOT EXISTS task_relations (
    task_id        BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    source_task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, source_task_id),
    CONSTRAINT ck_task_relation_not_self CHECK (task_id <> source_task_id)
);
CREATE INDEX IF NOT EXISTS idx_task_relations_source ON task_relations(source_task_id);

-- Task/asset provenance supplements the legacy assets.task_ids association. The
-- array remains the compatibility source for existing query and cleanup paths;
-- this relation records how each association was obtained for operator review.
CREATE TABLE IF NOT EXISTS task_asset_links (
    task_id        BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    asset_id       BIGINT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    source         TEXT NOT NULL DEFAULT 'system',
    source_summary TEXT NOT NULL DEFAULT '',
    source_node_id BIGINT REFERENCES exploration_nodes(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_task_asset_links_asset ON task_asset_links(asset_id, task_id);
CREATE INDEX IF NOT EXISTS idx_task_asset_links_node ON task_asset_links(source_node_id)
    WHERE source_node_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_task_asset_links_upd ON task_asset_links;
CREATE TRIGGER trg_task_asset_links_upd BEFORE UPDATE ON task_asset_links
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Keep provenance rows synchronized when existing asset upsert paths append or
-- remove task ids. Detailed callers overwrite the generic source after upsert.
CREATE OR REPLACE FUNCTION sync_task_asset_links() RETURNS trigger AS $$
BEGIN
    INSERT INTO task_asset_links(task_id, asset_id, source, source_summary)
    SELECT task.id, NEW.id, 'system', '任务执行期间自动关联'
    FROM unnest(NEW.task_ids) AS requested(task_id)
    JOIN tasks task ON task.id=requested.task_id AND task.deleted_at IS NULL
    ON CONFLICT (task_id, asset_id) DO NOTHING;

    DELETE FROM task_asset_links link
    WHERE link.asset_id=NEW.id
      AND NOT (link.task_id=ANY(NEW.task_ids));
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_assets_task_links ON assets;
CREATE TRIGGER trg_assets_task_links AFTER INSERT OR UPDATE OF task_ids ON assets
    FOR EACH ROW EXECUTE FUNCTION sync_task_asset_links();

-- Existing installations receive an auditable legacy source without rewriting
-- task_ids. Ignore stale array ids that no longer resolve to a live task.
INSERT INTO task_asset_links(task_id, asset_id, source, source_summary)
SELECT task.id, asset.id, 'legacy', '由历史任务资产关联迁移'
FROM assets asset
CROSS JOIN LATERAL unnest(asset.task_ids) AS requested(task_id)
JOIN tasks task ON task.id=requested.task_id AND task.deleted_at IS NULL
ON CONFLICT (task_id, asset_id) DO NOTHING;

-- Ordered task-level LLM failover chain. A quota-exhausted entry is skipped
-- until the user saves/resets the chain, which clears all failure state.
CREATE TABLE IF NOT EXISTS task_llm_profiles (
    task_id          BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    profile_id       BIGINT NOT NULL REFERENCES llm_profiles(id) ON DELETE CASCADE,
    position         INTEGER NOT NULL CHECK (position >= 0),
    status           TEXT NOT NULL DEFAULT 'ready'
                       CHECK (status IN ('ready','quota_exhausted')),
    last_error       TEXT,
    exhausted_at     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, profile_id),
    UNIQUE (task_id, position)
);
CREATE INDEX IF NOT EXISTS idx_task_llm_profiles_order ON task_llm_profiles(task_id, position);
CREATE INDEX IF NOT EXISTS idx_task_llm_profiles_profile ON task_llm_profiles(profile_id, task_id);
CREATE INDEX IF NOT EXISTS idx_tasks_llm_profile ON tasks(llm_profile_id) WHERE llm_profile_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_active_llm_profile ON tasks(active_llm_profile_id) WHERE active_llm_profile_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_task_llm_profiles_upd ON task_llm_profiles;
CREATE TRIGGER trg_task_llm_profiles_upd BEFORE UPDATE ON task_llm_profiles
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One-time-compatible backfill: old pinned tasks become one-entry chains. A user
-- can still clear the chain later because the update path also clears the legacy
-- llm_profile_id column, preventing this block from re-adding it on restart.
INSERT INTO task_llm_profiles(task_id, profile_id, position)
SELECT t.id, t.llm_profile_id, 0
FROM tasks t
WHERE t.llm_profile_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM task_llm_profiles x WHERE x.task_id=t.id)
ON CONFLICT DO NOTHING;
UPDATE tasks t
SET active_llm_profile_id = t.llm_profile_id
WHERE t.active_llm_profile_id IS NULL
  AND t.llm_profile_id IS NOT NULL
  AND EXISTS (SELECT 1 FROM task_llm_profiles x WHERE x.task_id=t.id AND x.profile_id=t.llm_profile_id);

-- 任务测试范围（资产覆盖度的分母 + 授权边界）。
--   自动填(source='auto')：insertAssets 顶层按 worker 显式插入的资产类型加保守范围
--     （root_domain→root_domain，subdomain/service/endpoint→subdomain(host)，ip→ip）；
--     side-effect 派生的资产不入范围（钩子在 handler 顶层，派生在 db 层内部）。
--   agent 填(source='agent')：add_task_scope 加 company/root_domain/subdomain/ip。
-- 覆盖度 = 匹配 active 行的 assets（分母）中，被 fact 节点锚定过的占比（分子）。
CREATE TABLE IF NOT EXISTS task_scope (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('company','root_domain','subdomain','ip','cidr','icp','keyword')),
    company_id  BIGINT REFERENCES companies(id) ON DELETE CASCADE,  -- kind='company'
    domain      TEXT,          -- root_domain / subdomain
    net         CIDR,          -- ip / cidr
    value       TEXT,          -- icp / keyword
    source      TEXT NOT NULL DEFAULT 'auto' CHECK (source IN ('auto','agent','manual')),
    reason      TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 旧库升级：扩展任务范围，使其与企业范围的单文本框识别能力一致。
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS value TEXT;
ALTER TABLE task_scope DROP CONSTRAINT IF EXISTS task_scope_kind_check;
ALTER TABLE task_scope ADD CONSTRAINT task_scope_kind_check
    CHECK (kind IN ('company','root_domain','subdomain','ip','cidr','icp','keyword'));
-- 去重：同一 task 的同一条范围只存一次（自动填批量插入靠它幂等）。
DROP INDEX IF EXISTS uq_task_scope;
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_scope_v2 ON task_scope(
    task_id, kind, COALESCE(domain,''), COALESCE(net::text,''), COALESCE(company_id,0), COALESCE(value,''));
CREATE INDEX IF NOT EXISTS idx_ts_domain  ON task_scope(domain) WHERE kind IN ('root_domain','subdomain');
CREATE INDEX IF NOT EXISTS idx_ts_net     ON task_scope USING GIST(net inet_ops) WHERE kind IN ('ip','cidr');
CREATE INDEX IF NOT EXISTS idx_ts_company ON task_scope(company_id) WHERE kind = 'company';

-- 越界台账：范围闸门拦截到的越界尝试（只用于展示/纠偏，不参与授权判定）。
CREATE TABLE IF NOT EXISTS scope_violations (
    id         BIGSERIAL PRIMARY KEY,
    task_id    BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL DEFAULT 'scope_gate',
    target     TEXT NOT NULL DEFAULT '',
    detail     TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_scope_violations_task_time ON scope_violations(task_id, created_at DESC);

-- =====================================================================
-- E. Agents / 提示词模板 / 变量目录
-- =====================================================================
CREATE TABLE IF NOT EXISTS agents (
    id                BIGSERIAL PRIMARY KEY,
    key               TEXT NOT NULL UNIQUE CHECK (key ~ '^[a-z][a-z0-9_]*$'),
    name              TEXT NOT NULL,
    description       TEXT,
    role              TEXT NOT NULL,
    builtin           BOOLEAN NOT NULL DEFAULT true,
    enabled           BOOLEAN NOT NULL DEFAULT true,
    llm_profile_id    BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    current_prompt_id BIGINT,
    max_turns         INTEGER NOT NULL DEFAULT 0,
    run_seconds       INTEGER NOT NULL DEFAULT 1200,
    web_search        BOOLEAN NOT NULL DEFAULT false,
    interactive_shell BOOLEAN NOT NULL DEFAULT false,
    wrapup_prompt     TEXT NOT NULL DEFAULT '',
    wrapup_max_turns  INTEGER NOT NULL DEFAULT 0,
    task_timeout_wrapup_prompt    TEXT NOT NULL DEFAULT '',
    task_timeout_wrapup_max_turns INTEGER NOT NULL DEFAULT 0,
    trigger_run_mode     TEXT    NOT NULL DEFAULT 'serial'  CHECK (trigger_run_mode IN ('serial','parallel')),
    trigger_merge_mode   TEXT    NOT NULL DEFAULT 'all' CHECK (trigger_merge_mode IN ('by_task','all','none')),
    trigger_max_parallel INTEGER NOT NULL DEFAULT 5,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT agents_role_ck CHECK (role IN ('goals','main','planner','worker','assistant'))
);
-- 加列迁移(已发版,旧库升级补列;新库 CREATE 已含。迁移不带 CHECK:旧库存量安全 + 后端写入白名单兜底)。
ALTER TABLE agents ADD COLUMN IF NOT EXISTS trigger_run_mode     TEXT    NOT NULL DEFAULT 'serial';
ALTER TABLE agents ADD COLUMN IF NOT EXISTS trigger_merge_mode   TEXT    NOT NULL DEFAULT 'all';
ALTER TABLE agents ADD COLUMN IF NOT EXISTS trigger_max_parallel INTEGER NOT NULL DEFAULT 5;
-- tool_profile_origin：工具绑定所有权。system = 由代码 profile 校准（目前只有 planner），
-- user = 用户改过绑定，启动校准不得覆盖。
ALTER TABLE agents ADD COLUMN IF NOT EXISTS tool_profile_origin TEXT NOT NULL DEFAULT 'user';
-- per-agent LLM 绑定(agent 级默认模型):列自初版即在上方 CREATE 中,此 ALTER 仅为极旧库兜底(幂等)。
ALTER TABLE agents ADD COLUMN IF NOT EXISTS llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL;
-- run_seconds 单次 run 墙钟默认 600→1200:只改列默认(影响将来新插入的行),不动旧库存量行。
ALTER TABLE agents ALTER COLUMN run_seconds SET DEFAULT 1200;
CREATE INDEX IF NOT EXISTS idx_agents_llm_profile ON agents(llm_profile_id) WHERE llm_profile_id IS NOT NULL;
DROP TRIGGER IF EXISTS trg_agents_upd ON agents;
CREATE TRIGGER trg_agents_upd BEFORE UPDATE ON agents
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Per-(agent, LLM profile) reasoning-effort overrides. The effort itself stays a
-- property of the profile; this table only changes the request parameter for one
-- agent on that profile. Empty values are deletions, not rows.
-- Provider-side balance snapshots are display-only; routing never reads them.
CREATE TABLE IF NOT EXISTS llm_quota_snapshots (
    profile_id  BIGINT PRIMARY KEY REFERENCES llm_profiles(id) ON DELETE CASCADE,
    template    TEXT NOT NULL DEFAULT '',
    snapshot    JSONB,
    checked_at  TIMESTAMPTZ,
    last_error  TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS agent_profile_effort_overrides (
    agent_key        TEXT NOT NULL REFERENCES agents(key) ON DELETE CASCADE,
    profile_id       BIGINT NOT NULL REFERENCES llm_profiles(id) ON DELETE CASCADE,
    reasoning_effort TEXT NOT NULL CHECK (reasoning_effort IN ('low','medium','high','xhigh','max')),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_key, profile_id)
);
CREATE INDEX IF NOT EXISTS idx_apeo_profile ON agent_profile_effort_overrides(profile_id);

CREATE TABLE IF NOT EXISTS agent_prompts (
    id            BIGSERIAL PRIMARY KEY,
    agent_id      BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    version       INT NOT NULL,
    template_text TEXT NOT NULL,
    note          TEXT,
    updated_by    TEXT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (agent_id, version)
);
-- append_text：渲染在**正文之后、代码尾段之前**的追加段。与 template_text 分开存，
-- 是为了让外部场景（如 benchmark）只追加「本场景特有的几句话」，而不必复制整份内置
-- 提示词——内置提示词改了，追加段自动跟随，不会悄悄漂移成旧分支。
ALTER TABLE agent_prompts ADD COLUMN IF NOT EXISTS append_text TEXT;
-- origin：正文所有权。system = 跟随代码默认（启动时可被 reconcile 升级），
-- user = 用户自定义（任何启动迁移都不得覆盖）。append_text 始终独立保留。
ALTER TABLE agent_prompts ADD COLUMN IF NOT EXISTS origin TEXT NOT NULL DEFAULT 'user';

-- 循环外键：agents.current_prompt_id → agent_prompts.id（需在两表创建后加）
DO $$ BEGIN
    ALTER TABLE agents ADD CONSTRAINT fk_agents_curprompt
        FOREIGN KEY (current_prompt_id) REFERENCES agent_prompts(id) ON DELETE SET NULL;
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

CREATE TABLE IF NOT EXISTS agent_prompt_vars (
    id          BIGSERIAL PRIMARY KEY,
    agent_id    BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    var_name    TEXT NOT NULL,
    description TEXT,
    example     TEXT,
    source      TEXT NOT NULL CHECK (source IN ('exploration','runtime','distilled')),
    UNIQUE (agent_id, var_name)
);

-- =====================================================================
-- F. MCP 服务
-- =====================================================================
CREATE TABLE IF NOT EXISTS mcp_servers (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    transport   TEXT NOT NULL CHECK (transport IN ('stdio','http','sse')),
    command     TEXT,
    args        JSONB NOT NULL DEFAULT '[]',
    env         JSONB NOT NULL DEFAULT '{}',
    url         TEXT,
    enabled     BOOLEAN NOT NULL DEFAULT true,
    insecure    BOOLEAN NOT NULL DEFAULT false,  -- http: 跳过 TLS 证书校验(自签证书场景, issue #108)
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Allow legacy MCP SSE servers on databases created before SSE support.
ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS mcp_servers_transport_check;
ALTER TABLE mcp_servers ADD CONSTRAINT mcp_servers_transport_check
    CHECK (transport IN ('stdio','http','sse'));
-- 旧库补列(schema.sql 每次启动都会 Exec)。
ALTER TABLE mcp_servers ADD COLUMN IF NOT EXISTS insecure BOOLEAN NOT NULL DEFAULT false;
DROP TRIGGER IF EXISTS trg_mcp_upd ON mcp_servers;
CREATE TRIGGER trg_mcp_upd BEFORE UPDATE ON mcp_servers
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 默认数据源占位：ScopeSentry 资产同步 MCP（地址与认证均留空、未启用）。
-- 供「资产同步」页检测数据源是否已配置；用户在页面填入 url 与 X-API-Key 后再启用。
-- 仅在缺失时插入，绝不覆盖用户已配置/已启用的服务器（schema.sql 每次启动都会 Exec）。
INSERT INTO mcp_servers (name, transport, url, env, enabled)
VALUES ('ScopeSentry', 'http', NULL, '{"X-API-Key":""}', false)
ON CONFLICT (name) DO NOTHING;

CREATE TABLE IF NOT EXISTS mcp_tools_cache (
    id            BIGSERIAL PRIMARY KEY,
    server_id     BIGINT NOT NULL REFERENCES mcp_servers(id) ON DELETE CASCADE,
    tool_name     TEXT NOT NULL,
    description   TEXT,
    schema        JSONB,
    -- 工具级开关：false = 这个工具不注入任何 Agent 的工具面（全局，不分 Agent）。
    -- 重发现（刷新 / 启动自动发现）由 db.SaveMCPTools 按名字保留该标记。
    enabled       BOOLEAN NOT NULL DEFAULT true,
    discovered_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (server_id, tool_name)
);
-- 旧库补列(schema.sql 每次启动都会 Exec)。
ALTER TABLE mcp_tools_cache ADD COLUMN IF NOT EXISTS enabled BOOLEAN NOT NULL DEFAULT true;

-- =====================================================================
-- G. 可见性：agent × mcp / skill
-- =====================================================================
CREATE TABLE IF NOT EXISTS agent_visibility (
    agent_id      BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    resource_kind TEXT   NOT NULL CHECK (resource_kind IN ('mcp')),
    resource_id   BIGINT NOT NULL,
    mcp_tool_name TEXT   NOT NULL DEFAULT '',
    enabled       BOOLEAN NOT NULL DEFAULT true,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, resource_kind, resource_id, mcp_tool_name)
);
CREATE INDEX IF NOT EXISTS idx_vis_resource ON agent_visibility(resource_kind, resource_id);

CREATE TABLE IF NOT EXISTS agent_skill_visibility (
    agent_id   BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    skill_name TEXT   NOT NULL,
    enabled    BOOLEAN NOT NULL DEFAULT true,
    -- always=true 为「常驻技能」：正文整段注入该 agent 每次请求的 system 稳定段
    -- （缓存前缀内），不依赖模型主动调用 Skill 工具（分层注入的常量层，≤5 条）。
    always     BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, skill_name)
);
CREATE INDEX IF NOT EXISTS idx_askv_skill ON agent_skill_visibility(skill_name);
-- 常驻标记：旧库幂等补列。
ALTER TABLE agent_skill_visibility ADD COLUMN IF NOT EXISTS always BOOLEAN NOT NULL DEFAULT false;

-- Skill 调用账本（见 db/skill_usage.go）。一次 Skill() 调用一行，只记维度不记正文。
-- 刻意不设外键：任务/会话删除后统计仍要保留（与 llm_usage 同理），skill 本身也只是
-- 文件系统上的目录名，没有对应的表。
CREATE TABLE IF NOT EXISTS skill_usage (
    id             BIGSERIAL PRIMARY KEY,
    ts             TIMESTAMPTZ NOT NULL DEFAULT now(),
    skill          TEXT NOT NULL,
    agent_key      TEXT,
    task_id        BIGINT,
    exploration_id BIGINT,
    intent_id      BIGINT,
    session_id     TEXT,
    args_len       INTEGER NOT NULL DEFAULT 0,
    -- false = 模型点名了一个不存在的 skill(未命中)。这类行同样保留：它反映"想用但没有"
    -- 的缺口，是补 skill 的依据。
    found          BOOLEAN NOT NULL DEFAULT true
);
CREATE INDEX IF NOT EXISTS idx_skill_usage_skill ON skill_usage(skill, ts DESC);
CREATE INDEX IF NOT EXISTS idx_skill_usage_task  ON skill_usage(task_id);

-- 工具调用账本（见 db/tool_usage.go）。一次实际 CoreTool.Call 一行，只记归属维度，
-- 不保存工具参数或返回内容。刻意不设外键，任务、会话或自定义工具删除后仍保留统计。
CREATE TABLE IF NOT EXISTS tool_usage (
    id             BIGSERIAL PRIMARY KEY,
    ts             TIMESTAMPTZ NOT NULL DEFAULT now(),
    tool_key       TEXT NOT NULL,
    agent_key      TEXT,
    task_id        BIGINT,
    exploration_id BIGINT,
    intent_id      BIGINT,
    session_id     TEXT
);
CREATE INDEX IF NOT EXISTS idx_tool_usage_tool ON tool_usage(tool_key, ts DESC);
CREATE INDEX IF NOT EXISTS idx_tool_usage_task ON tool_usage(task_id);

-- =====================================================================
-- H. 内置工具目录
-- =====================================================================
CREATE TABLE IF NOT EXISTS tools (
    key         TEXT PRIMARY KEY,
    system      BOOLEAN NOT NULL DEFAULT true,
    description TEXT    NOT NULL DEFAULT '',
    schema      JSONB   NOT NULL DEFAULT '{}',
    agents      JSONB   NOT NULL DEFAULT '[]',
    enabled     BOOLEAN NOT NULL DEFAULT true,
    kind        TEXT    NOT NULL DEFAULT 'builtin',
    exec        JSONB   NOT NULL DEFAULT '{}',
    deferred    BOOLEAN NOT NULL DEFAULT false,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
DROP TRIGGER IF EXISTS trg_tools_upd ON tools;
CREATE TRIGGER trg_tools_upd BEFORE UPDATE ON tools
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- I. 会话（对话页）
-- =====================================================================
CREATE TABLE IF NOT EXISTS conversations (
    id             BIGSERIAL PRIMARY KEY,
    agent_key      TEXT NOT NULL,
    title          TEXT NOT NULL DEFAULT '',
    llm_profile_id BIGINT REFERENCES llm_profiles(id) ON DELETE SET NULL,
    pinned_at      TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE conversations ADD COLUMN IF NOT EXISTS pinned_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_conversations_llm_profile ON conversations(llm_profile_id) WHERE llm_profile_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_conversations_pinned ON conversations(pinned_at DESC) WHERE pinned_at IS NOT NULL;
-- 会话列表按 agent 过滤 + 分页计数，且排序尾部是 updated_at：此前这两列都没有索引，
-- 每次 2s 轮询都要全表排序。都是普通 B-tree（过滤/排序都用得上，无需 partial）。
CREATE INDEX IF NOT EXISTS idx_conversations_agent ON conversations(agent_key);
CREATE INDEX IF NOT EXISTS idx_conversations_updated ON conversations(updated_at DESC);
DROP TRIGGER IF EXISTS trg_conversations_upd ON conversations;
CREATE TRIGGER trg_conversations_upd BEFORE UPDATE ON conversations
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS conversation_activities (
    id                 BIGSERIAL PRIMARY KEY,
    conversation_id    BIGINT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    worker             TEXT,
    kind               TEXT,
    tool               TEXT,
    tool_use_id        TEXT,
    is_error           BOOLEAN NOT NULL DEFAULT false,
    summary            TEXT,
    detail             TEXT,
    input_tokens       INTEGER,
    output_tokens      INTEGER,
    cache_read_tokens  INTEGER,
    cache_write_tokens INTEGER,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_conv_act ON conversation_activities(conversation_id, id);
CREATE INDEX IF NOT EXISTS idx_conv_act_tool_call ON conversation_activities(conversation_id, tool_use_id, id)
  WHERE kind IN ('tool_use', 'tool_result');
-- 保留清理按 created_at 扫过期行。
CREATE INDEX IF NOT EXISTS idx_conv_act_created ON conversation_activities(created_at);

-- =====================================================================
-- J. Agent 触发器
-- =====================================================================
CREATE TABLE IF NOT EXISTS agent_triggers (
    id                          BIGSERIAL PRIMARY KEY,
    agent_key                   TEXT NOT NULL,
    enabled                     BOOLEAN NOT NULL DEFAULT true,
    interval_sec                INTEGER NOT NULL DEFAULT 0,
    on_finding                  BOOLEAN NOT NULL DEFAULT false,
    on_goal_met                 BOOLEAN NOT NULL DEFAULT false,
    on_task_timeout             BOOLEAN NOT NULL DEFAULT false,
    on_tool_call                BOOLEAN NOT NULL DEFAULT false,
    on_task_create              BOOLEAN NOT NULL DEFAULT false,
    interval_message            TEXT NOT NULL DEFAULT '',
    finding_message             TEXT NOT NULL DEFAULT '',
    goal_message                TEXT NOT NULL DEFAULT '',
    task_timeout_message        TEXT NOT NULL DEFAULT '',
    tool_call_message           TEXT NOT NULL DEFAULT '',
    task_create_message         TEXT NOT NULL DEFAULT '',
    tool_names                  TEXT NOT NULL DEFAULT '',
    last_fire                   TIMESTAMPTZ,
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_agent_triggers_agent ON agent_triggers(agent_key);
-- 加列迁移(已发版,旧库升级补列;新库 CREATE 已含这些列,ALTER 为 no-op)。幂等,每次启动可重复执行。
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS on_tool_call        BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS tool_call_message   TEXT    NOT NULL DEFAULT '';
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS tool_names          TEXT    NOT NULL DEFAULT '';
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS on_task_create      BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS task_create_message TEXT    NOT NULL DEFAULT '';
DROP TRIGGER IF EXISTS trg_agent_triggers_upd ON agent_triggers;
CREATE TRIGGER trg_agent_triggers_upd BEFORE UPDATE ON agent_triggers
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS scheduler_state (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT ''
);

-- =====================================================================
-- K. 拦截规则
-- =====================================================================
-- P20 任务级探索策略：结构化边界声明（JSONB 文档，见 policy 包）。NULL = 无策略，
-- 行为与从前完全一致（老任务不回溯，需要时在任务页点「恢复为全局默认」）。
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS exploration_policy JSONB;
-- 旧库把 status 约束换成含 policy_blocked 的新集合（幂等：先删后加）。
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_status_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_status_check
    CHECK (status IN ('created','running','paused','done','failed','timeout','policy_blocked'));

CREATE TABLE IF NOT EXISTS intercept_rules (
    id              BIGSERIAL PRIMARY KEY,
    name            TEXT NOT NULL,
    enabled         BOOLEAN NOT NULL DEFAULT true,
    priority        INTEGER NOT NULL DEFAULT 0,
    match_target    TEXT NOT NULL CHECK (match_target IN ('tool_name', 'tool_input')),
    match_type      TEXT NOT NULL CHECK (match_type IN ('string', 'regex')),
    pattern         TEXT NOT NULL,
    action          TEXT NOT NULL CHECK (action IN ('allow', 'deny', 'ask')),
    message         TEXT NOT NULL DEFAULT '',
    timeout_enabled BOOLEAN NOT NULL DEFAULT true,
    timeout_seconds INTEGER NOT NULL DEFAULT 60,
    timeout_action  TEXT    NOT NULL DEFAULT 'deny',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- P18 任务级规则：由「任务操作约束」编译而来（'' = 全局规则，保持既有语义）。
-- source_constraint_id 记录它由哪条约束生成，便于约束删除时一并清理与审计回溯。
ALTER TABLE intercept_rules ADD COLUMN IF NOT EXISTS task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE intercept_rules ADD COLUMN IF NOT EXISTS source_constraint_id BIGINT;
-- P20 规则来源：'' = 手工/内置 | 'constraint' = P18 约束编译 | 'policy' = 探索策略编译。
-- 策略规则按 source 整批替换（ReplaceTaskRulesBySource），与 P18 的按约束替换互不干扰。
ALTER TABLE intercept_rules ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT '';
-- argv 前缀规则（match_type='argv'）：pattern 是 JSON 字符串数组，只对 Bash 的
-- 单条简单命令做「程序+子命令」前缀匹配。旧库重建 CHECK 以接受新值。
ALTER TABLE intercept_rules DROP CONSTRAINT IF EXISTS intercept_rules_match_type_check;
ALTER TABLE intercept_rules ADD CONSTRAINT intercept_rules_match_type_check
    CHECK (match_type IN ('string', 'regex', 'argv'));
UPDATE intercept_rules SET source='constraint' WHERE source_constraint_id IS NOT NULL AND source='';
CREATE INDEX IF NOT EXISTS idx_intercept_rules_task ON intercept_rules(task_id) WHERE task_id <> '';

DROP TRIGGER IF EXISTS trg_intercept_rules_upd ON intercept_rules;
CREATE TRIGGER trg_intercept_rules_upd BEFORE UPDATE ON intercept_rules
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS intercept_pending (
    id              BIGSERIAL PRIMARY KEY,
    rule_id         BIGINT REFERENCES intercept_rules(id) ON DELETE SET NULL,
    conversation_id BIGINT REFERENCES conversations(id) ON DELETE CASCADE,
    task_id         TEXT,
    agent_name      TEXT NOT NULL DEFAULT '',
    tool_name       TEXT NOT NULL,
    tool_input      JSONB NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending', 'allowed', 'denied', 'timeout')),
    -- 判定理由:规则命中时为规则 message;LLM 兜底判定时为模型给的简短理由(前缀 [模型])。
    reason          TEXT NOT NULL DEFAULT '',
    decided_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_intercept_pending_status ON intercept_pending(status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_intercept_pending_task   ON intercept_pending(task_id, created_at DESC);
-- 补旧库:reason 列(已发版,加列要带 IF NOT EXISTS)。
ALTER TABLE intercept_pending ADD COLUMN IF NOT EXISTS reason TEXT NOT NULL DEFAULT '';
-- Detail payloads are lazy-loaded; NULL preserves the meaning of legacy history.
ALTER TABLE intercept_pending ADD COLUMN IF NOT EXISTS audit JSONB;
ALTER TABLE intercept_pending ADD COLUMN IF NOT EXISTS decision_source TEXT NOT NULL DEFAULT '';
UPDATE intercept_pending SET decision_source=CASE WHEN rule_id IS NOT NULL THEN 'rule'
 WHEN reason LIKE '[模型]%' THEN 'model' ELSE 'unknown' END WHERE decision_source='';

-- =====================================================================
-- L. 漏洞发现持久化
-- =====================================================================
CREATE TABLE IF NOT EXISTS findings (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    node_id     BIGINT REFERENCES exploration_nodes(id) ON DELETE SET NULL,
    vulnclass   TEXT NOT NULL DEFAULT '',
    -- 漏洞名称(可读标题)；为空时前端回退展示 vulnclass。severity 取值：
    -- critical 严重 / high 高 / medium 中 / low 低（不加 CHECK，与 status 一致由 server 白名单校验）。
    name        TEXT NOT NULL DEFAULT '',
    severity    TEXT NOT NULL DEFAULT '',
    summary     TEXT NOT NULL DEFAULT '',
    evidence    TEXT NOT NULL DEFAULT '',
    worker      TEXT NOT NULL DEFAULT '',
    asset_ids   JSONB NOT NULL DEFAULT '[]',
    -- 处置状态：pending 待处理 / in_progress 处理中 / confirmed 已确认 / resolved 已处理 / fixed 已修复 /
    -- false_positive 误报 / ignored 忽略 / duplicate 重复 / risk_accepted 风险接受 /
    -- retracted 已撤回(复测推翻,墓碑保留不进报告正文,原因见 retract_reason) /
    -- ruled_out 已排除(反证闭合:counterevidence 点名控制点) /
    -- open_proof_gap 存疑待补证(proof_gap 写清缺什么;候选不得静默关闭)。
    -- 取值不加 CHECK：旧库靠下面的 ALTER 补列,CHECK 无法回填,统一由 server 侧白名单校验。
    status      TEXT NOT NULL DEFAULT 'pending',
    -- 置信度诚实标定：high 可复现触发链 / medium 直接观察到强异常但未构造完整对照 /
    -- low 据指纹/版本/现象推断。空=未标定(报告会点名)。
    confidence  TEXT NOT NULL DEFAULT '',
    -- ruled_out 的反证：点名阻断该候选的控制点/机制,以及它为何不在攻击者路径上。
    counterevidence TEXT NOT NULL DEFAULT '',
    -- open_proof_gap 的缺口：缺什么信息、下一步怎么补（"没找到控制点 ≠ 安全"）。
    proof_gap   TEXT NOT NULL DEFAULT '',
    -- 漏洞详细报告(Markdown)；默认空,仅详情页读取/展示,不进列表接口以免 payload 膨胀。
    report      TEXT NOT NULL DEFAULT '',
    -- 空报告巡检：最近一次触发 reporter 补写的时间与次数（默认 2 次封顶）。
    report_patrol_at       TIMESTAMPTZ,
    report_patrol_attempts INT NOT NULL DEFAULT 0,
    -- 撤回原因(status='retracted' 时必填语义):复测推翻后写入,随报告「已撤回」段展示。
    retract_reason TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE findings ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS name   TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS report TEXT NOT NULL DEFAULT '';
-- 空报告巡检状态（旧库幂等补列）。
ALTER TABLE findings ADD COLUMN IF NOT EXISTS report_patrol_at TIMESTAMPTZ;
ALTER TABLE findings ADD COLUMN IF NOT EXISTS report_patrol_attempts INT NOT NULL DEFAULT 0;
-- 撤回原因(status='retracted')：旧库幂等补列。
ALTER TABLE findings ADD COLUMN IF NOT EXISTS retract_reason TEXT NOT NULL DEFAULT '';
-- 候选闭合(strix 三态纪律)：confidence 诚实标定 + ruled_out 反证 + open_proof_gap 缺口。旧库幂等补列。
ALTER TABLE findings ADD COLUMN IF NOT EXISTS confidence      TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS counterevidence TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS proof_gap       TEXT NOT NULL DEFAULT '';
-- 发现协作（第二批）：负责人/截止时间/CVSS/CVE 关联/修复建议。旧库幂等补列。
ALTER TABLE findings ADD COLUMN IF NOT EXISTS assignee    TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS due_at      TIMESTAMPTZ;
ALTER TABLE findings ADD COLUMN IF NOT EXISTS cvss_score  DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE findings ADD COLUMN IF NOT EXISTS cve_ids     JSONB NOT NULL DEFAULT '[]';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS remediation TEXT NOT NULL DEFAULT '';
-- Route A: independent 3-stage Verifier state ('' = legacy row, 'pending_verify' | 'proven' | 'refuted' | 'needs_human_confirm').
ALTER TABLE findings ADD COLUMN IF NOT EXISTS verify_status     TEXT    NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS verified_by       TEXT    NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS verify_reason     TEXT    NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS is_non_replayable BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS idx_findings_verify_pending ON findings(task_id, id) WHERE verify_status = 'pending_verify';
CREATE INDEX IF NOT EXISTS idx_findings_task ON findings(task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_findings_node_id ON findings(node_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_findings_time ON findings(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_findings_status ON findings(status, created_at DESC);
-- 「按资产」视图靠 asset_ids @> '[<id>]' 反查发现,没有这个 GIN 索引就是全表扫。
CREATE INDEX IF NOT EXISTS idx_findings_asset_ids ON findings USING GIN(asset_ids jsonb_path_ops);
-- 空报告巡检扫描：只关心还没有详细报告、且有探索节点的行。
CREATE INDEX IF NOT EXISTS idx_findings_report_patrol ON findings(report_patrol_at NULLS FIRST)
    WHERE COALESCE(report,'') = '' AND node_id IS NOT NULL AND task_id IS NOT NULL;

-- LLM 模型价格表（每百万 token，USD）。model='default' 作为未登记模型的兜底；
-- 没有精确行且 default 不存在/全 0 时，成本接口把 token 标为 unpriced，不伪造成本。
CREATE TABLE IF NOT EXISTS llm_prices (
    model                  TEXT PRIMARY KEY,
    input_per_million      DOUBLE PRECISION NOT NULL DEFAULT 0,
    output_per_million     DOUBLE PRECISION NOT NULL DEFAULT 0,
    cache_read_per_million DOUBLE PRECISION NOT NULL DEFAULT 0,
    cache_write_per_million DOUBLE PRECISION NOT NULL DEFAULT 0,
    -- 谷时窗口：空 start/end = 全天峰时价；start > end 表示跨午夜。
    offpeak_start          TIME,
    offpeak_end            TIME,
    offpeak_timezone       TEXT NOT NULL DEFAULT 'Asia/Shanghai',
    offpeak_weekends       BOOLEAN NOT NULL DEFAULT false,
    offpeak_cn_holidays    BOOLEAN NOT NULL DEFAULT false,
    offpeak_cn_workdays_as_weekend BOOLEAN NOT NULL DEFAULT false,
    offpeak_input_per_million      DOUBLE PRECISION NOT NULL DEFAULT 0,
    offpeak_output_per_million     DOUBLE PRECISION NOT NULL DEFAULT 0,
    offpeak_cache_read_per_million DOUBLE PRECISION NOT NULL DEFAULT 0,
    offpeak_cache_write_per_million DOUBLE PRECISION NOT NULL DEFAULT 0,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 0.9.15 已存在的 llm_prices 没有谷时列，幂等补列。
-- offpeak_start/offpeak_end 是 0.9.15 的单窗口字段，仅用于迁移；运行期以
-- llm_price_offpeak_windows 为准（一个模型可配置多个谷时时段）。
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_start TIME;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_end TIME;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_timezone TEXT NOT NULL DEFAULT 'Asia/Shanghai';
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_weekends BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_cn_holidays BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_cn_workdays_as_weekend BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_input_per_million DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_output_per_million DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_cache_read_per_million DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_prices ADD COLUMN IF NOT EXISTS offpeak_cache_write_per_million DOUBLE PRECISION NOT NULL DEFAULT 0;

-- 中国法定节假日与调休补班日历：holiday = 全天谷时，workday = 调休补班工作日。
-- 随版本幂等播种官方日程（2025–2027），并允许通过 API/UI 增删未来年份或自定义优惠日。
CREATE TABLE IF NOT EXISTS llm_holiday_calendar (
    day     DATE PRIMARY KEY,
    kind    TEXT NOT NULL CHECK (kind IN ('holiday', 'workday')),
    name    TEXT NOT NULL DEFAULT '',
    builtin BOOLEAN NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS idx_llm_holiday_calendar_kind_day ON llm_holiday_calendar(kind, day);

-- 一个模型可以有多个不相连的谷时时段（如 DeepSeek 的两段优惠时间）。
-- start > end 表示跨午夜；时区沿用 llm_prices.offpeak_timezone。
CREATE TABLE IF NOT EXISTS llm_price_offpeak_windows (
    model      TEXT NOT NULL REFERENCES llm_prices(model) ON DELETE CASCADE,
    position   INTEGER NOT NULL DEFAULT 0,
    start_time TIME NOT NULL,
    end_time   TIME NOT NULL,
    PRIMARY KEY (model, position),
    CHECK (start_time <> end_time)
);

-- 单窗口 → 多窗口迁移。每次启动都会执行，复制后清空旧列，后续启动即为空操作。
INSERT INTO llm_price_offpeak_windows(model, position, start_time, end_time)
SELECT model, 0, offpeak_start, offpeak_end
FROM llm_prices
WHERE offpeak_start IS NOT NULL AND offpeak_end IS NOT NULL
ON CONFLICT (model, position) DO NOTHING;
UPDATE llm_prices SET offpeak_start = NULL, offpeak_end = NULL
WHERE offpeak_start IS NOT NULL OR offpeak_end IS NOT NULL;

-- API 令牌：给 Prometheus/自动化用的长期凭据；只存 SHA-256，明文只返回一次。
CREATE TABLE IF NOT EXISTS api_tokens (
    id           BIGSERIAL PRIMARY KEY,
    name         TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    scopes       TEXT NOT NULL DEFAULT 'admin',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_api_tokens_active ON api_tokens(id) WHERE revoked_at IS NULL;

-- 审计事件：只记变更类请求，足够回答「谁在什么时候改了什么」。
CREATE TABLE IF NOT EXISTS audit_events (
    id         BIGSERIAL PRIMARY KEY,
    actor      TEXT NOT NULL DEFAULT '',
    method     TEXT NOT NULL,
    path       TEXT NOT NULL,
    status     INTEGER NOT NULL,
    ip         TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_audit_events_created ON audit_events(created_at DESC);

-- 交付物台账：一份可签收的交付物，多次版本，签收绑定到具体版本。
-- 与 findings/report 的分工：报告是任务材料，交付物是「发给客户的正式版本」。
CREATE TABLE IF NOT EXISTS deliverables (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL,
    kind        TEXT NOT NULL DEFAULT 'pentest',
    task_id     BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    company_id  BIGINT REFERENCES companies(id) ON DELETE SET NULL,
    campaign_id BIGINT REFERENCES campaigns(id) ON DELETE SET NULL,
    status      TEXT NOT NULL DEFAULT 'draft',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_deliverables_task ON deliverables(task_id);
CREATE INDEX IF NOT EXISTS idx_deliverables_company ON deliverables(company_id);
CREATE INDEX IF NOT EXISTS idx_deliverables_campaign ON deliverables(campaign_id);

CREATE TABLE IF NOT EXISTS deliverable_versions (
    id             BIGSERIAL PRIMARY KEY,
    deliverable_id BIGINT NOT NULL REFERENCES deliverables(id) ON DELETE CASCADE,
    version        INTEGER NOT NULL,
    report_md      TEXT NOT NULL DEFAULT '',
    sha256         TEXT NOT NULL DEFAULT '',
    note           TEXT NOT NULL DEFAULT '',
    created_by     TEXT NOT NULL DEFAULT 'operator',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (deliverable_id, version)
);
CREATE INDEX IF NOT EXISTS idx_deliverable_versions_deliverable ON deliverable_versions(deliverable_id, version DESC);

CREATE TABLE IF NOT EXISTS deliverable_acceptances (
    id             BIGSERIAL PRIMARY KEY,
    deliverable_id BIGINT NOT NULL REFERENCES deliverables(id) ON DELETE CASCADE,
    version_id     BIGINT NOT NULL REFERENCES deliverable_versions(id) ON DELETE CASCADE,
    accepted_by    TEXT NOT NULL DEFAULT 'operator',
    note           TEXT NOT NULL DEFAULT '',
    accepted_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_deliverable_acceptances_deliverable ON deliverable_acceptances(deliverable_id, id DESC);

-- 发现评论：单管理员场景下是处置记录/沟通留痕；finding 删除时级联。
CREATE TABLE IF NOT EXISTS finding_comments (
    id         BIGSERIAL PRIMARY KEY,
    finding_id BIGINT NOT NULL REFERENCES findings(id) ON DELETE CASCADE,
    author     TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_finding_comments_finding ON finding_comments(finding_id, id);

-- 手动复测属于独立会话；结论与原漏洞处置状态分开保存。
CREATE TABLE IF NOT EXISTS finding_retests (
    id BIGSERIAL PRIMARY KEY,
    finding_id BIGINT NOT NULL REFERENCES findings(id) ON DELETE CASCADE,
    conversation_id BIGINT UNIQUE REFERENCES conversations(id) ON DELETE SET NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','completed','failed','stopped')),
    verdict TEXT NOT NULL DEFAULT '' CHECK (verdict IN ('','reproduced','fixed','inconclusive')),
    notes TEXT NOT NULL DEFAULT '',
    snapshot JSONB NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    evidence TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_finding_retests_history ON finding_retests(finding_id, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_finding_retests_active ON finding_retests(finding_id)
    WHERE status IN ('pending','running');

-- 删除会话保留复测记录，同时解除尚未结束的复测占用。
CREATE OR REPLACE FUNCTION stop_deleted_conversation_retest() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE finding_retests SET status='stopped', error='复测会话已删除', finished_at=now()
    WHERE conversation_id=OLD.id AND status IN ('pending','running');
    RETURN OLD;
END;
$$;
DROP TRIGGER IF EXISTS trg_conversation_retest_delete ON conversations;
CREATE TRIGGER trg_conversation_retest_delete BEFORE DELETE ON conversations
    FOR EACH ROW EXECUTE FUNCTION stop_deleted_conversation_retest();

ALTER TABLE findings ADD COLUMN IF NOT EXISTS evidence_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE findings ADD COLUMN IF NOT EXISTS report_evidence_version BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS traffic_evidence_snapshots (
    id TEXT PRIMARY KEY,
    source_traffic_id TEXT NOT NULL,
    captured_at BIGINT NOT NULL,
    url TEXT NOT NULL,
    method TEXT NOT NULL,
    status INTEGER NOT NULL,
    content_type TEXT NOT NULL DEFAULT '',
    req_head TEXT NOT NULL,
    resp_head TEXT NOT NULL,
    req_hash TEXT NOT NULL,
    resp_hash TEXT NOT NULL,
    req_len BIGINT NOT NULL,
    resp_len BIGINT NOT NULL,
    unreferenced_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS finding_traffic_bindings (
    id BIGSERIAL PRIMARY KEY,
    finding_id BIGINT NOT NULL REFERENCES findings(id) ON DELETE CASCADE,
    snapshot_id TEXT NOT NULL REFERENCES traffic_evidence_snapshots(id),
    role TEXT NOT NULL DEFAULT 'supporting',
    note TEXT NOT NULL DEFAULT '',
    position INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(finding_id, snapshot_id)
);
CREATE INDEX IF NOT EXISTS idx_finding_traffic_order ON finding_traffic_bindings(finding_id, position, id);
CREATE INDEX IF NOT EXISTS idx_finding_traffic_snapshot ON finding_traffic_bindings(snapshot_id);

-- =====================================================================
-- M. 后端日志持久化
-- =====================================================================
CREATE TABLE IF NOT EXISTS server_logs (
    id         BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    level      TEXT NOT NULL DEFAULT 'info',
    tag        TEXT NOT NULL DEFAULT '',
    text       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_server_logs_id ON server_logs(id DESC);
-- 数据保留按 created_at 清理；idx_server_logs_id 是给页面翻页的（id DESC），
-- 方向与过滤条件都对不上，清理时用不上。
CREATE INDEX IF NOT EXISTS idx_server_logs_created ON server_logs(created_at);

-- Independent /btw history and the latest provider-ready main checkpoint.
CREATE TABLE IF NOT EXISTS side_question_sessions (
    session_key TEXT PRIMARY KEY,
    conversation_id BIGINT REFERENCES conversations(id) ON DELETE CASCADE,
    task_id BIGINT REFERENCES tasks(id) ON DELETE CASCADE,
    exploration_id BIGINT REFERENCES explorations(id) ON DELETE CASCADE,
    intent_id BIGINT REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    run_id BIGINT NOT NULL,
    version BIGINT NOT NULL,
    snapshot JSONB NOT NULL,
    generation BIGINT NOT NULL DEFAULT 0,
    CHECK ((conversation_id IS NOT NULL AND task_id IS NULL AND exploration_id IS NULL AND intent_id IS NULL)
        OR (conversation_id IS NULL AND task_id IS NOT NULL AND exploration_id IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_side_sessions_conv ON side_question_sessions(conversation_id);
CREATE INDEX IF NOT EXISTS idx_side_sessions_task ON side_question_sessions(task_id);
CREATE INDEX IF NOT EXISTS idx_side_sessions_exp ON side_question_sessions(exploration_id);
CREATE INDEX IF NOT EXISTS idx_side_sessions_intent ON side_question_sessions(intent_id);

CREATE TABLE IF NOT EXISTS side_question_requests (
    id TEXT PRIMARY KEY,
    ordinal BIGSERIAL UNIQUE,
    session_key TEXT NOT NULL REFERENCES side_question_sessions(session_key) ON DELETE CASCADE,
    generation BIGINT NOT NULL,
    client_id TEXT NOT NULL,
    question TEXT NOT NULL,
    answer TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('running','completed','failed','cancelled','interrupted')),
    error TEXT NOT NULL DEFAULT '',
    model JSONB NOT NULL,
    snapshot_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    sequence BIGINT NOT NULL DEFAULT 0,
    usage JSONB NOT NULL DEFAULT '{}',
    UNIQUE(session_key,generation,client_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_side_request_running ON side_question_requests(session_key) WHERE status='running';
CREATE INDEX IF NOT EXISTS idx_side_requests_history ON side_question_requests(session_key,ordinal DESC);

-- Additive v3 archive fields; old archives restore these as empty objects.
ALTER TABLE side_question_sessions ADD COLUMN IF NOT EXISTS memory JSONB NOT NULL DEFAULT '{}';
ALTER TABLE side_question_sessions ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS idx_side_sessions_updated ON side_question_sessions(updated_at);
ALTER TABLE side_question_requests ADD COLUMN IF NOT EXISTS context_info JSONB NOT NULL DEFAULT '{}';

-- =====================================================================
-- 资产拦截规则（全局黑名单）
-- 独立于 §K 命令拦截(intercept_rules)：intercept_rules 匹配工具名/入参文本，
-- 这张表匹配「目标资产」——全等/模糊的域名·IP·URL 以及 CIDR 网段。
-- 仅存规则；具体的匹配/拦截逻辑在别处实现。
-- kind 七种：
--   exact_domain / exact_ip / exact_url  —— 全等匹配
--   fuzzy_domain / fuzzy_ip / fuzzy_url  —— 模糊匹配
--   cidr                                 —— CIDR 网段
-- =====================================================================
CREATE TABLE IF NOT EXISTS asset_intercept_rules (
    id          BIGSERIAL PRIMARY KEY,
    enabled     BOOLEAN NOT NULL DEFAULT true,
    kind        TEXT NOT NULL CHECK (kind IN (
                    'exact_domain', 'exact_ip', 'exact_url',
                    'fuzzy_domain', 'fuzzy_ip', 'fuzzy_url',
                    'cidr')),
    pattern     TEXT NOT NULL,
    note        TEXT NOT NULL DEFAULT '',
    builtin     BOOLEAN NOT NULL DEFAULT false,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_asset_intercept_enabled ON asset_intercept_rules(enabled);
DROP TRIGGER IF EXISTS trg_asset_intercept_rules_upd ON asset_intercept_rules;
CREATE TRIGGER trg_asset_intercept_rules_upd BEFORE UPDATE ON asset_intercept_rules
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- 任务级资产拦截/允许规则
-- 与全局 asset_intercept_rules 同构（kind/pattern/note/enabled），但按 task_id
-- 关联、随任务级联删除；创建任务时录入、任务详情里可编辑。
-- action: 'block'=拦截(禁止测试)  'allow'=允许(白名单)。
-- 执行判定：先按 拦截规则(全局 ∪ 任务block) 匹配，命中即禁止；未命中且该任务存在
-- 启用的 allow 规则时，须命中某条 allow 才放行，否则「不允许测试」。
-- =====================================================================
CREATE TABLE IF NOT EXISTS task_intercept_rules (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    enabled     BOOLEAN NOT NULL DEFAULT true,
    action      TEXT NOT NULL DEFAULT 'block' CHECK (action IN ('block','allow')),
    kind        TEXT NOT NULL CHECK (kind IN (
                    'exact_domain', 'exact_ip', 'exact_url',
                    'fuzzy_domain', 'fuzzy_ip', 'fuzzy_url',
                    'cidr')),
    pattern     TEXT NOT NULL,
    note        TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_task_intercept_task ON task_intercept_rules(task_id);
-- 补旧库(本会话早前建过该表、无 action 列)：加列(带 IF NOT EXISTS)。
ALTER TABLE task_intercept_rules ADD COLUMN IF NOT EXISTS action TEXT NOT NULL DEFAULT 'block';
DROP TRIGGER IF EXISTS trg_task_intercept_rules_upd ON task_intercept_rules;
CREATE TRIGGER trg_task_intercept_rules_upd BEFORE UPDATE ON task_intercept_rules
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- M. 漏洞 IM 推送
--
-- 三张表刻意分开，核心是**爆炸半径**：写漏洞的那个事务(RecordFindingTx，
-- 持任务行锁)只允许做一次盲 INSERT，不读渠道表、不跑用户的过滤规则。否则
-- 一条配错的 webhook 过滤条件就能污染/中止事务，导致漏洞存不进去。
--
--   notification_channels   渠道实例配置(可变、含凭据、UI 管理)
--   notification_events     事件事实(写漏洞事务内盲插，含渲染快照)
--   notification_deliveries 投递任务(事务外 fan-out 产生，承载状态/重试/批次)
-- =====================================================================

-- 渠道实例：同一 kind 可配任意多个(如「应急群」「日常群」各一个钉钉机器人)。
-- kind 取值由 server 侧白名单校验，不加 CHECK：与 findings.status 同理，
-- 后续加渠道不应要求改表结构。
CREATE TABLE IF NOT EXISTS notification_channels (
    id           BIGSERIAL PRIMARY KEY,
    name         TEXT NOT NULL,
    -- dingtalk 钉钉 / feishu 飞书 / wecom 企业微信 / webhook 通用 / telegram / email
    kind         TEXT NOT NULL,
    enabled      BOOLEAN NOT NULL DEFAULT true,
    -- 凭据(明文存储，UI 掩码回显；见 server 侧 maskChannelSecrets)。六种渠道字段差异极大，
    -- 统一 JSONB + Go 侧按 kind 严格校验，避免为每渠道加一堆 NULL 列：
    --   dingtalk {webhook,secret}
    --   feishu   {webhook,secret}
    --   wecom    {webhook}
    --   webhook  {url,method,content_type,headers{},body_template}
    --   telegram {bot_token,chat_id,base_url}
    --   email    {host,port,username,password,from,to[],tls}
    config       JSONB NOT NULL DEFAULT '{}',
    -- 推送时机：realtime 命中即推 / digest 进批次按全局周期汇总成一条。
    mode         TEXT NOT NULL DEFAULT 'realtime',
    -- 过滤条件，字段全部可选(缺省=不过滤)：
    --   min_severity       ''|low|medium|high|critical
    --   task_ids/asset_ids 空数组=不限；非空则须交集非空
    --   vulnclass_include/exclude 关键词数组(大小写不敏感子串)；include 空=全收
    --   on_status_change   bool，仅 realtime 模式有意义
    filter       JSONB NOT NULL DEFAULT '{}',
    -- 每分钟投递上限；0=不限流。默认 20 对齐钉钉/企微官方硬限。
    -- 超限不丢消息，只把投递推迟到下一个 tick。
    rate_per_min INTEGER NOT NULL DEFAULT 20,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
DROP TRIGGER IF EXISTS trg_notification_channels_upd ON notification_channels;
CREATE TRIGGER trg_notification_channels_upd BEFORE UPDATE ON notification_channels
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 事件事实。由 RecordFindingTx / 状态变更事务**同事务**写入，保证「漏洞落库」
-- 与「推送任务存在」原子一致——不存在提交成功但没入队、消息永久丢失的窗口。
-- snapshot 刻意冗余：漏洞事后会被改名/改级别/改状态，推送内容应反映「事发当时」，
-- 且 fan-out 与渲染不必回查 findings/tasks/assets 多张表。
-- finding 删除后事件不级联删除：与 findings 表「任务删除仍独立留存」的语义一致。
CREATE TABLE IF NOT EXISTS notification_events (
    id         BIGSERIAL PRIMARY KEY,
    -- finding_created | finding_status_changed
    kind       TEXT NOT NULL,
    finding_id BIGINT NOT NULL,
    snapshot   JSONB NOT NULL,
    -- fan-out 幂等标记：dispatcher 按此列取待分派事件，处理完置 true。
    -- 用列而非删行，以便投递历史能回溯到事件。
    fanned_out BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_notification_events_pending
    ON notification_events(id) WHERE NOT fanned_out;
-- 保留清理按 created_at 扫过期行（事件此前只增不减；投递行随事件级联删除）。
CREATE INDEX IF NOT EXISTS idx_notification_events_created ON notification_events(created_at);

-- 投递任务：一条事件 × 一个启用渠道 = 一行。fan-out 在事务外做，所以渠道
-- 后开不会补历史(与 agent_triggers 的「迟开 trigger 不补历史」语义一致，
-- 避免启用渠道时一次性刷屏历史积压)。
-- channel_id 级联删除：渠道配置都没了，其投递历史无意义。
CREATE TABLE IF NOT EXISTS notification_deliveries (
    id          BIGSERIAL PRIMARY KEY,
    event_id    BIGINT NOT NULL REFERENCES notification_events(id) ON DELETE CASCADE,
    channel_id  BIGINT NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE,
    -- pending 待发 / sent 已发 / failed 重试耗尽(可手动重发) / skipped 渠道停用或批次取消
    -- pending 待发 / sending 已被某 dispatcher 领取(租约未到期) / sent 已发 /
    -- failed 重试耗尽或永久失败(可手动重发) / skipped 渠道停用。取值不加 CHECK，
    -- 与 findings.status 同理，由 server 侧白名单校验。
    state       TEXT NOT NULL DEFAULT 'pending',
    attempts    INTEGER NOT NULL DEFAULT 0,
    -- 兼作「下次可领取时间」与「租约到期时间」：领取时把它推到未来即构成租约，
    -- 于是「租约未到期」与「未到重试时间」共用同一个条件表达，不需要额外的
    -- lease_until 列。进程崩溃留下的 sending 行会因租约到期被下一轮重新领取。
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error  TEXT NOT NULL DEFAULT '',
    -- digest 模式同批次共享；realtime 恒为 NULL。整批渲染成一条消息后一起置 sent。
    batch_id    BIGINT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_notification_deliveries_due
    ON notification_deliveries(next_attempt_at) WHERE state='pending';
CREATE INDEX IF NOT EXISTS idx_notification_deliveries_history
    ON notification_deliveries(id DESC);
CREATE INDEX IF NOT EXISTS idx_notification_deliveries_batch
    ON notification_deliveries(batch_id) WHERE batch_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_notification_deliveries_channel
    ON notification_deliveries(channel_id, id DESC);

-- P21 情报/测绘查询台账：既做审计（谁在什么时候用什么表达式查了什么），也做平台侧
-- 的每日配额计数（FOFA 自己的额度之外再加一道闸，防模型一天把额度刷光）。
-- 刻意**不**级联删除任务：任务删了，查询花掉的额度也是花掉了，账要留着。
CREATE TABLE IF NOT EXISTS intel_queries (
    id          BIGSERIAL PRIMARY KEY,
    provider    TEXT NOT NULL,
    expr        TEXT NOT NULL,
    -- 服务端报告的总命中数（不是返回条数）；失败时记 0。
    total_hits  INTEGER NOT NULL DEFAULT 0,
    returned    INTEGER NOT NULL DEFAULT 0,
    task_id     TEXT NOT NULL DEFAULT '',
    intent_id   BIGINT NOT NULL DEFAULT 0,
    worker      TEXT NOT NULL DEFAULT '',
    error       TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_intel_queries_created ON intel_queries(created_at DESC);

-- P22 计划任务：按结构化频率（每 N 分钟/小时、每天 HH:MM、每周 W HH:MM）到点自动建任务。
-- task_spec 存"每次原样建一个任务"的规格（与创建任务 API 同形状的子集）——刻意存整份
-- 而不是引用模板：模板是给人预填表单用的，计划任务要的是**确定的可重放规格**，
-- 模板后来被改了不该悄悄改变已在跑的计划。频率同样存 JSONB（sched.Frequency）。
CREATE TABLE IF NOT EXISTS task_schedules (
    id           BIGSERIAL PRIMARY KEY,
    name         TEXT NOT NULL,
    enabled      BOOLEAN NOT NULL DEFAULT true,
    task_spec    JSONB NOT NULL DEFAULT '{}',
    frequency    JSONB NOT NULL DEFAULT '{}',
    -- create = 按 task_spec 建任务；pause/resume = 控制 target_task_id 指定的任务。
    action       TEXT NOT NULL DEFAULT 'create',
    target_task_id TEXT NOT NULL DEFAULT '',
    -- IANA 时区；空/非法时后端回退 Asia/Shanghai（北京时间）。
    timezone     TEXT NOT NULL DEFAULT 'Asia/Shanghai',
    -- create 动作的可选自动暂停墙钟时间（HH:MM，空=不自动暂停）；到点会派生一条
    -- 一次性 pause 计划，绑定本次新建的任务。
    auto_pause_date TEXT NOT NULL DEFAULT '',
    auto_pause_at   TEXT NOT NULL DEFAULT '',
    -- next_run_at 兼作"到期判据"与"CAS 锁"：到点先把 next_run_at 推到下一次（原子），
    -- 推成功的那次才去建任务，于是多 tick/多实例/重启都不会重复建。
    -- 进程停机期间错过的次数不追补（开机只跑一次），改由人工用「立即运行」补。
    next_run_at  TIMESTAMPTZ,
    last_run_at  TIMESTAMPTZ,
    last_task_id TEXT NOT NULL DEFAULT '',
    last_error   TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE task_schedules ADD COLUMN IF NOT EXISTS action TEXT NOT NULL DEFAULT 'create';
ALTER TABLE task_schedules ADD COLUMN IF NOT EXISTS target_task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE task_schedules ADD COLUMN IF NOT EXISTS timezone TEXT NOT NULL DEFAULT 'Asia/Shanghai';
ALTER TABLE task_schedules ADD COLUMN IF NOT EXISTS auto_pause_date TEXT NOT NULL DEFAULT '';
ALTER TABLE task_schedules ADD COLUMN IF NOT EXISTS auto_pause_at TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_task_schedules_due ON task_schedules(next_run_at) WHERE enabled;

-- 每次到点触发一份账本：唯一键 (schedule_id, scheduled_at) 让重复 tick/多实例
-- 无法建出同一个 occurrence；状态只由创建任务所在事务写入，崩溃不会留下"排期已推进、
-- 任务却没建成"的静默空洞。
CREATE TABLE IF NOT EXISTS schedule_runs (
    id           BIGSERIAL PRIMARY KEY,
    schedule_id  BIGINT NOT NULL REFERENCES task_schedules(id) ON DELETE CASCADE,
    scheduled_at TIMESTAMPTZ NOT NULL,
    state        TEXT NOT NULL DEFAULT 'claimed',
    task_id      TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (schedule_id, scheduled_at)
);
CREATE INDEX IF NOT EXISTS idx_schedule_runs_recent ON schedule_runs(schedule_id, scheduled_at DESC);

-- P23 公司级知识层：跨任务、跨人的"这家公司已知什么"。
-- 与探索图的分工：探索图是**一个任务**的推理过程（goal/intent/fact/finding 及其血缘），
-- 公司知识是**沉淀下来、已被复核过**的结论（"WAF 是 X""登录口在 Y""上次测过 Z 已修"），
-- 供同公司的其它任务以只读背景知识读到。
-- 刻意只做显式沉淀（工具/按钮），不做自动灌入：跨任务结论质量参差，自动沉淀会把"已知"
-- 变成噪音。status 只两态（active/deprecated）：废弃保留痕迹（与发现撤回同款纪律）。
CREATE TABLE IF NOT EXISTS company_knowledge (
    id           BIGSERIAL PRIMARY KEY,
    company_id   BIGINT NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
    -- fact 事实 / conclusion 结论 / asset_hint 资产线索 / playbook_hint 打法提示
    -- （封闭词表，取值不加 CHECK，由 server 侧白名单归一，与 findings.status 同理）
    kind         TEXT NOT NULL DEFAULT 'fact',
    summary      TEXT NOT NULL,
    detail       TEXT NOT NULL DEFAULT '',
    -- 来源可回溯：哪个任务、哪个图节点沉淀来的（节点可能属于上游任务）。
    source_task_id TEXT NOT NULL DEFAULT '',
    source_node_id BIGINT NOT NULL DEFAULT 0,
    -- 置信度：high / medium / low / 空（空 = 没标，不猜）。
    confidence   TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'active',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    deprecated_at TIMESTAMPTZ,
    deprecated_reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_company_knowledge_company
    ON company_knowledge(company_id, id DESC);

-- 指纹打法库（全局）：某个目标被【打穿】（worker 记下据点）后，自动沉淀的
-- 「目标指纹 → 攻击手法」卡片。与 company_knowledge 的区别：
--   * 全局共享（跨客户），靠指纹匹配，不按公司隔离；
--   * 记录的是打法步骤与证据，不只是一条结论；
--   * 有使用/成功/失败计数，检索按"指纹匹配度 → 成功率 → 最近验证"排序，越用越准。
CREATE TABLE IF NOT EXISTS attack_playbooks (
    id              BIGSERIAL PRIMARY KEY,
    -- 规范化后的指纹 JSON（technologies 小写排序 / favicon_mmh3 / service_name / port / page_title）
    fingerprint     JSONB NOT NULL,
    -- sha256(规范化指纹)：匹配与去重键
    fingerprint_key TEXT NOT NULL,
    -- 手法 slug（如 shiro-rememberme-deser）；同一指纹可以有多套打法
    technique_key   TEXT NOT NULL,
    title           TEXT NOT NULL,
    summary         TEXT NOT NULL DEFAULT '',
    steps           TEXT NOT NULL DEFAULT '',
    evidence        TEXT NOT NULL DEFAULT '',
    confidence      TEXT NOT NULL DEFAULT 'high',
    -- exploit=完整利用链；technique=过程技巧（绕过 CDN/WAF/人机验证/限速等，未打穿也允许）
    card_kind       TEXT NOT NULL DEFAULT 'exploit',
    -- technique 卡的障碍标签（JSON 字符串数组，如 ["waf","captcha"]）
    barriers        JSONB NOT NULL DEFAULT '[]'::jsonb,
    source_task_id  TEXT NOT NULL DEFAULT '',
    source_node_id  BIGINT NOT NULL DEFAULT 0,
    -- 来源客户（审计用；不参与匹配，也提示"这条知识来自哪次作业"）
    source_company  TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'active',
    deprecated_reason TEXT NOT NULL DEFAULT '',
    revision        INT NOT NULL DEFAULT 1,
    uses            INT NOT NULL DEFAULT 0,
    successes       INT NOT NULL DEFAULT 0,
    failures        INT NOT NULL DEFAULT 0,
    last_outcome    TEXT NOT NULL DEFAULT '',
    last_note       TEXT NOT NULL DEFAULT '',
    last_used_at    TIMESTAMPTZ,
    last_verified_at TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_attack_playbooks_key
    ON attack_playbooks(fingerprint_key, technique_key);
CREATE INDEX IF NOT EXISTS idx_attack_playbooks_status
    ON attack_playbooks(status, successes DESC, updated_at DESC);

-- 打法卡内容历史：自动沉淀/人工编辑覆盖前先冻结旧内容。
-- revision 只记次数，这里保存可读快照，避免一次错误复盘永久覆盖一张好卡。
CREATE TABLE IF NOT EXISTS attack_playbook_revisions (
    id               BIGSERIAL PRIMARY KEY,
    playbook_id      BIGINT NOT NULL REFERENCES attack_playbooks(id) ON DELETE CASCADE,
    revision         INT NOT NULL,
    fingerprint      JSONB NOT NULL,
    fingerprint_key  TEXT NOT NULL,
    technique_key    TEXT NOT NULL,
    title            TEXT NOT NULL,
    summary          TEXT NOT NULL DEFAULT '',
    steps            TEXT NOT NULL DEFAULT '',
    evidence         TEXT NOT NULL DEFAULT '',
    confidence       TEXT NOT NULL DEFAULT '',
    card_kind        TEXT NOT NULL DEFAULT 'exploit',
    barriers         JSONB NOT NULL DEFAULT '[]'::jsonb,
    source_task_id   TEXT NOT NULL DEFAULT '',
    source_node_id   BIGINT NOT NULL DEFAULT 0,
    source_company   TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT '',
    archived_by      TEXT NOT NULL DEFAULT 'auto',
    archived_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_attack_playbook_revisions_card
    ON attack_playbook_revisions(playbook_id, revision DESC, id DESC);
-- 部分成果沉淀（技巧卡）迁移：旧库补列，旧卡按完整打进(exploit)、空 barriers。
ALTER TABLE attack_playbooks ADD COLUMN IF NOT EXISTS card_kind TEXT NOT NULL DEFAULT 'exploit';
ALTER TABLE attack_playbooks ADD COLUMN IF NOT EXISTS barriers JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE attack_playbook_revisions ADD COLUMN IF NOT EXISTS card_kind TEXT NOT NULL DEFAULT 'exploit';
ALTER TABLE attack_playbook_revisions ADD COLUMN IF NOT EXISTS barriers JSONB NOT NULL DEFAULT '[]'::jsonb;

-- CVE 库（全局）：人工维护的 CVE 详情、受影响产品/版本、指纹与利用脚本。
--
-- 与 attack_playbooks 的分工：打法库是"打穿后沉淀"的实战卡片；CVE 库是人工录入的
-- 漏洞知识，匹配只是**线索**（不是漏洞证据），脚本执行也必须走现有授权/审批门。
CREATE TABLE IF NOT EXISTS cve_library (
    id                  BIGSERIAL PRIMARY KEY,
    cve_id              TEXT NOT NULL,              -- 规范化大写 CVE-YYYY-NNNN
    title               TEXT NOT NULL,
    severity            TEXT NOT NULL DEFAULT 'medium', -- critical|high|medium|low
    cvss_score          NUMERIC(3,1) NOT NULL DEFAULT 0,
    vendor              TEXT NOT NULL DEFAULT '',
    description         TEXT NOT NULL DEFAULT '',   -- Markdown 详细介绍
    affected_products   JSONB NOT NULL DEFAULT '[]'::jsonb, -- 一组受影响产品（共用同一版本约束）
    version_constraint  TEXT NOT NULL DEFAULT '',   -- 如 ">= 1.2.0, < 1.3.0"
    fingerprint         JSONB NOT NULL DEFAULT '{}'::jsonb, -- PlaybookFingerprint 同构
    recon_syntax        TEXT NOT NULL DEFAULT '',   -- FOFA/Hunter/Shodan 等测绘语法，一行一条
    probe_guide         TEXT NOT NULL DEFAULT '',   -- 脚本不可用时的检测/手工验证指引
    refs                JSONB NOT NULL DEFAULT '[]'::jsonb,
    exploit_script      TEXT NOT NULL DEFAULT '',
    exploit_language    TEXT NOT NULL DEFAULT '',   -- python3|bash|sh|ruby|perl|php|node|pwsh
    exploit_filename    TEXT NOT NULL DEFAULT '',   -- 仅展示；落盘名由服务端生成
    exploit_usage       TEXT NOT NULL DEFAULT '',   -- 参数/环境变量说明
    exploit_sha256      TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'active',
    deprecated_reason   TEXT NOT NULL DEFAULT '',
    revision            INT NOT NULL DEFAULT 1,
    uses                INT NOT NULL DEFAULT 0,     -- lookup 命中次数
    executions          INT NOT NULL DEFAULT 0,     -- cve_exploit 提交次数（不是成功数）
    last_used_at        TIMESTAMPTZ,
    last_executed_at    TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 老库补列：测绘语法（FOFA/Hunter/Shodan）随 CVE 卡片维护，可被 lookup_cves 带出。
ALTER TABLE cve_library ADD COLUMN IF NOT EXISTS recon_syntax TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS uq_cve_library_cve_id ON cve_library(cve_id);
CREATE INDEX IF NOT EXISTS idx_cve_library_status
    ON cve_library(status, executions DESC, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_cve_library_language
    ON cve_library(exploit_language) WHERE exploit_script <> '';
CREATE INDEX IF NOT EXISTS idx_cve_library_products
    ON cve_library USING GIN(affected_products);

DROP TRIGGER IF EXISTS trg_cve_library_updated_at ON cve_library;
CREATE TRIGGER trg_cve_library_updated_at BEFORE UPDATE ON cve_library
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- P43 凭据尝试台账：对**哪个目标的哪个账号**试了几次凭据。
--
-- 为什么要有这张表（而不是从 tool_executions 里现算）：护栏要拦的是"对同一个账号试太多次"
-- ——域账号被锁会让客户业务中断，这跟"禁 DROP TABLE / rm -rf"是同一类事（别把目标搞坏），
-- 而在此之前它是唯一没人管的一类。按 (task, host, account) 计数需要索引，现算既慢又脆。
--
-- 它同时是**交付物证据**："本次作业对 db01 的 svc_backup 尝试了 3 次"正是客户复盘要看的
-- 东西，所以它进报告，不只是内部计数。
--
-- 口径要说清（报告与审批卡同样要写）：记的是**尝试次数**，不是失败次数。shell 层分不出
-- 成败，宁可多问一句——误报的代价是人工点一下，漏报的代价是客户的账号被锁。
CREATE TABLE IF NOT EXISTS credential_attempts (
    id         BIGSERIAL PRIMARY KEY,
    task_id    BIGINT NOT NULL,
    host       TEXT NOT NULL,
    account    TEXT NOT NULL DEFAULT '',
    -- 识别出这条命令用的是什么手法（hydra/nxc/sshpass…），给人看的。
    tool       TEXT NOT NULL DEFAULT '',
    command    TEXT NOT NULL DEFAULT '',
    -- spray 为真 = 这条命令**本身就是成批尝试**（爆破器，或带了口令表/用户名表）：
    -- 一次调用可能是几百次真实尝试，按"次数"计没有意义。
    spray      BOOLEAN NOT NULL DEFAULT false,
    at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_cred_attempts_budget
    ON credential_attempts (task_id, host, account, at DESC);
CREATE INDEX IF NOT EXISTS idx_cred_attempts_task
    ON credential_attempts (task_id, id);
-- 保留清理按 at 扫过期行（此前这张表没有任何回收路径，随使用线性增长）。
CREATE INDEX IF NOT EXISTS idx_cred_attempts_at
    ON credential_attempts (at);
-- 全局凭据尝试台账：按时间倒序翻页。
CREATE INDEX IF NOT EXISTS idx_cred_attempts_global
    ON credential_attempts (at DESC, id DESC);

-- 漏洞案例（P2-7）：把同一根因/同一资产的重复上报归并成一个独立缺陷。
-- 原始 findings 保留为成员；案例持有统一报告与版本，报告编辑用 report_version 做 CAS。
CREATE TABLE IF NOT EXISTS finding_cases (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    origin_task_id  BIGINT NOT NULL,
    title           TEXT NOT NULL,
    reason          TEXT NOT NULL,
    severity        TEXT NOT NULL DEFAULT '',
    severity_reason TEXT NOT NULL DEFAULT '',
    report          TEXT NOT NULL DEFAULT '',
    version         BIGINT NOT NULL DEFAULT 1,
    report_version  BIGINT NOT NULL DEFAULT 0,
    active          BOOLEAN NOT NULL DEFAULT true,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 老库的 finding_cases 建于 updated_at 列加入之前；CREATE TABLE IF NOT EXISTS 不会补列。
ALTER TABLE finding_cases ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS idx_finding_cases_task ON finding_cases(task_id);

CREATE TABLE IF NOT EXISTS finding_case_members (
    finding_id BIGINT PRIMARY KEY REFERENCES findings(id) ON DELETE CASCADE,
    case_id    BIGINT NOT NULL REFERENCES finding_cases(id) ON DELETE CASCADE,
    joined_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_finding_case_members_case ON finding_case_members(case_id);

CREATE TABLE IF NOT EXISTS finding_case_events (
    id          BIGSERIAL PRIMARY KEY,
    case_id     BIGINT NOT NULL REFERENCES finding_cases(id) ON DELETE CASCADE,
    action      TEXT NOT NULL,
    actor       TEXT NOT NULL,
    reason      TEXT NOT NULL,
    finding_ids JSONB NOT NULL DEFAULT '[]',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 疑似分组建议：同一任务里评分达到阈值的发现对/组，等人或 reporter 采纳。
CREATE TABLE IF NOT EXISTS finding_case_suggestions (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    finding_ids JSONB NOT NULL,
    title       TEXT NOT NULL,
    reason      TEXT NOT NULL,
    score       INT NOT NULL DEFAULT 0,
    state       TEXT NOT NULL DEFAULT 'pending',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(task_id, finding_ids)
);
CREATE INDEX IF NOT EXISTS idx_finding_case_suggestions_task
    ON finding_case_suggestions(task_id, state);

-- 统一报告的新鲜度：任一成员被修改或移出，案例 version 前进；已保存的
-- report_version 不等于 version 时，导出与界面必须标记统一报告待更新。
CREATE OR REPLACE FUNCTION finding_case_version_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE cid BIGINT;
BEGIN
    IF TG_TABLE_NAME = 'findings' THEN
        IF OLD IS NOT DISTINCT FROM NEW THEN RETURN NEW; END IF;
        SELECT case_id INTO cid FROM finding_case_members WHERE finding_id=NEW.id;
    ELSE
        cid := OLD.case_id;
    END IF;
    IF cid IS NOT NULL THEN
        UPDATE finding_cases SET version=version+1, updated_at=now() WHERE id=cid;
    END IF;
    RETURN NULL;
END $$;
DROP TRIGGER IF EXISTS finding_case_finding_changed ON findings;
CREATE TRIGGER finding_case_finding_changed AFTER UPDATE ON findings
FOR EACH ROW EXECUTE FUNCTION finding_case_version_changed();
DROP TRIGGER IF EXISTS finding_case_member_changed ON finding_case_members;
CREATE TRIGGER finding_case_member_changed AFTER DELETE ON finding_case_members
FOR EACH ROW EXECUTE FUNCTION finding_case_version_changed();

-- 人工否决：这一对发现明确不是同一漏洞，候选评分与建议生成都不再提。
CREATE TABLE IF NOT EXISTS finding_case_blocks (
    left_id    BIGINT NOT NULL REFERENCES findings(id) ON DELETE CASCADE,
    right_id   BIGINT NOT NULL REFERENCES findings(id) ON DELETE CASCADE,
    reason     TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(left_id, right_id),
    CHECK(left_id < right_id)
);

-- =====================================================================
-- 红队执行面（P0）：执行元数据 / 凭据尝试结果 / 凭据验证流水
-- =====================================================================

-- 结构化执行上下文：隧道、凭据使用、文件传输把自己的关键字段写进 meta，
-- 供据点/隧道面板按 tool 与状态直接查询；command 仍是执行事实，meta 只是索引。
ALTER TABLE tool_executions ADD COLUMN IF NOT EXISTS meta JSONB NOT NULL DEFAULT '{}'::jsonb;
CREATE INDEX IF NOT EXISTS idx_tool_exec_tool_status
    ON tool_executions(tool, status, created_at DESC);

-- 凭据尝试台账扩展：把一次尝试关联到具体凭据与执行，并记录可核对的执行结果。
-- outcome='success' 只表示命令退出码为 0，**不代表凭据已验证**；
-- 是否可用以 credential_checks 的证据记录为准（verified 必须附证据）。
ALTER TABLE credential_attempts ADD COLUMN IF NOT EXISTS credential_id BIGINT;
ALTER TABLE credential_attempts ADD COLUMN IF NOT EXISTS intent_id BIGINT;
ALTER TABLE credential_attempts ADD COLUMN IF NOT EXISTS execution_id BIGINT;
ALTER TABLE credential_attempts ADD COLUMN IF NOT EXISTS outcome TEXT NOT NULL DEFAULT 'unknown';
ALTER TABLE credential_attempts ADD COLUMN IF NOT EXISTS outcome_note TEXT NOT NULL DEFAULT '';
ALTER TABLE credential_attempts ADD COLUMN IF NOT EXISTS outcome_at TIMESTAMPTZ;
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname='ck_cred_attempts_outcome') THEN
    ALTER TABLE credential_attempts ADD CONSTRAINT ck_cred_attempts_outcome
      CHECK (outcome IN ('unknown','pending','success','failure','locked'));
  END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_cred_attempts_exec
    ON credential_attempts(execution_id) WHERE execution_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_cred_attempts_cred
    ON credential_attempts(credential_id, at DESC) WHERE credential_id IS NOT NULL;

-- 凭据验证 / 复核流水：多次事件，节点 payload 的 targets 只保留合并后的最新视图。
CREATE TABLE IF NOT EXISTS credential_checks (
    id            BIGSERIAL PRIMARY KEY,
    node_id       BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    exploration_id BIGINT NOT NULL,
    host          TEXT NOT NULL,
    port          INT NOT NULL DEFAULT 0,
    service       TEXT NOT NULL DEFAULT '',
    result        TEXT NOT NULL
                  CHECK (result IN ('verified','failed','locked','expired','unknown')),
    evidence      TEXT NOT NULL DEFAULT '',
    note          TEXT NOT NULL DEFAULT '',
    observed_at   TIMESTAMPTZ,
    valid_until   TIMESTAMPTZ,
    origin        TEXT NOT NULL DEFAULT 'agent',
    actor         TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_cred_checks_node
    ON credential_checks(node_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_cred_checks_host
    ON credential_checks(lower(host), service, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_cred_checks_exploration
    ON credential_checks(exploration_id, created_at DESC);

-- =====================================================================
-- P1 编排面：战役目标/阶段/状态 + 任务阶段归属
-- =====================================================================
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS goal TEXT NOT NULL DEFAULT '';
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS scope JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS phase TEXT NOT NULL DEFAULT '';
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS starts_at TIMESTAMPTZ;
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS ends_at TIMESTAMPTZ;
-- 战役级凭据尝试预算/30分钟：-1=继承全局，0=不限，>0=本战役任务默认预算（任务级可再覆盖）。
ALTER TABLE campaigns ADD COLUMN IF NOT EXISTS credential_attempt_budget INTEGER NOT NULL DEFAULT -1;

CREATE TABLE IF NOT EXISTS campaign_phases (
    id          BIGSERIAL PRIMARY KEY,
    campaign_id BIGINT NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    position    INT NOT NULL DEFAULT 0,
    status      TEXT NOT NULL DEFAULT 'planned',
    note        TEXT NOT NULL DEFAULT '',
    starts_at   TIMESTAMPTZ,
    ends_at     TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_campaign_phases
    ON campaign_phases(campaign_id, position, id);
DROP TRIGGER IF EXISTS trg_campaign_phases_upd ON campaign_phases;
CREATE TRIGGER trg_campaign_phases_upd BEFORE UPDATE ON campaign_phases
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE tasks ADD COLUMN IF NOT EXISTS campaign_phase_id BIGINT
    REFERENCES campaign_phases(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_campaign_phase
    ON tasks(campaign_phase_id) WHERE campaign_phase_id IS NOT NULL;

-- =====================================================================
-- 资产范围策略：exact=只测明确登记的主机（旧行为）；target=目标所属全资产
-- （同 eTLD+1 + 同公司跨根域 + 本任务发现/锚定资产）。
-- 存量任务保持 exact；新任务由 CreateTask 代码默认 target。
-- =====================================================================
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS asset_scope_policy TEXT NOT NULL DEFAULT 'exact';
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname='tasks_asset_scope_policy_check') THEN
    ALTER TABLE tasks ADD CONSTRAINT tasks_asset_scope_policy_check
      CHECK (asset_scope_policy IN ('exact','target'));
  END IF;
END $$;
-- 策略自动写入的范围行用 source='policy'，便于切换策略时只撤销策略行。
ALTER TABLE task_scope DROP CONSTRAINT IF EXISTS task_scope_source_check;
ALTER TABLE task_scope ADD CONSTRAINT task_scope_source_check
    CHECK (source IN ('auto','agent','manual','policy'));

-- Task timeout transitions are operational events, not task-creation watermarks.
-- No historical backfill: installing a new trigger must not replay old actions.
CREATE TABLE IF NOT EXISTS task_timeout_events (
    id BIGSERIAL PRIMARY KEY,
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    description TEXT NOT NULL,
    goal TEXT NOT NULL,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_trigger_ids BIGINT[] NOT NULL DEFAULT '{}',
    claim_token TEXT NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    consumed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_task_timeout_events_pending ON task_timeout_events(id) WHERE consumed_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_task_timeout_events_task ON task_timeout_events(task_id);
CREATE INDEX IF NOT EXISTS idx_task_timeout_events_occurred ON task_timeout_events(occurred_at);
CREATE OR REPLACE FUNCTION record_task_timeout_transition() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status='timeout' AND OLD.status IS DISTINCT FROM NEW.status
       AND OLD.deleted_at IS NULL AND NEW.deleted_at IS NULL
       AND OLD.archived_at IS NULL AND NEW.archived_at IS NULL THEN
        INSERT INTO task_timeout_events(task_id,description,goal) VALUES(NEW.id,COALESCE(NEW.description,''),COALESCE(NEW.goal,''));
    END IF;
    RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS task_timeout_transition ON tasks;
CREATE TRIGGER task_timeout_transition AFTER UPDATE OF status ON tasks FOR EACH ROW EXECUTE FUNCTION record_task_timeout_transition();

-- Atomic completion receipts; deleting a document does not turn an old retry
-- into a new creation. Old clients without an operation key remain compatible.
CREATE TABLE IF NOT EXISTS aggregate_deliverable_requests (
    owner TEXT NOT NULL,
    operation_key TEXT NOT NULL,
    request_sha TEXT NOT NULL,
    deliverable_id BIGINT REFERENCES deliverables(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(owner,operation_key)
);
CREATE INDEX IF NOT EXISTS idx_aggregate_deliverable_requests_created ON aggregate_deliverable_requests(created_at);

-- =====================================================================
-- N. IM 双向控制（钉钉 Stream / 飞书长连接）
--
-- 连接凭据与允许用户分开：连接描述「机器人是谁」，允许用户描述「谁可以下指令」。
-- 所有消息先落 im_messages 再处理，唯一键 (connection_id, platform_msg_id) 是平台
-- 重试的幂等边界；im_actions 与 audit_events 共同保留可追溯的操作来源。
-- =====================================================================
CREATE TABLE IF NOT EXISTS im_connections (
    id                BIGSERIAL PRIMARY KEY,
    name              TEXT NOT NULL,
    platform          TEXT NOT NULL,
    enabled           BOOLEAN NOT NULL DEFAULT false,
    app_id            TEXT NOT NULL DEFAULT '',
    app_secret        TEXT NOT NULL DEFAULT '',
    extra             JSONB NOT NULL DEFAULT '{}',
    status            TEXT NOT NULL DEFAULT 'disabled',
    last_error        TEXT NOT NULL DEFAULT '',
    last_connected_at TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(platform, app_id)
);
DROP TRIGGER IF EXISTS trg_im_connections_upd ON im_connections;
CREATE TRIGGER trg_im_connections_upd BEFORE UPDATE ON im_connections
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS im_allowed_users (
    id           BIGSERIAL PRIMARY KEY,
    platform     TEXT NOT NULL,
    user_id      TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    role         TEXT NOT NULL DEFAULT 'viewer' CHECK (role IN ('viewer','operator')),
    enabled      BOOLEAN NOT NULL DEFAULT true,
    note         TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(platform, user_id)
);
DROP TRIGGER IF EXISTS trg_im_allowed_users_upd ON im_allowed_users;
CREATE TRIGGER trg_im_allowed_users_upd BEFORE UPDATE ON im_allowed_users
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS im_messages (
    id              BIGSERIAL PRIMARY KEY,
    connection_id   BIGINT NOT NULL REFERENCES im_connections(id) ON DELETE CASCADE,
    platform_msg_id TEXT NOT NULL,
    chat_id         TEXT NOT NULL DEFAULT '',
    chat_type       TEXT NOT NULL DEFAULT '',
    sender_id       TEXT NOT NULL DEFAULT '',
    sender_name     TEXT NOT NULL DEFAULT '',
    text            TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL DEFAULT 'received',
    task_id         BIGINT,
    conversation_id BIGINT,
    reply           TEXT NOT NULL DEFAULT '',
    error           TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    processed_at    TIMESTAMPTZ,
    UNIQUE(connection_id, platform_msg_id)
);
CREATE INDEX IF NOT EXISTS idx_im_messages_created ON im_messages(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_im_messages_state ON im_messages(state, created_at);

CREATE TABLE IF NOT EXISTS im_conversations (
    id              BIGSERIAL PRIMARY KEY,
    connection_id   BIGINT NOT NULL REFERENCES im_connections(id) ON DELETE CASCADE,
    chat_id         TEXT NOT NULL,
    sender_id       TEXT NOT NULL,
    conversation_id BIGINT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    last_message_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(connection_id, chat_id, sender_id)
);
CREATE INDEX IF NOT EXISTS idx_im_conversations_conv ON im_conversations(conversation_id);

CREATE TABLE IF NOT EXISTS im_actions (
    id         BIGSERIAL PRIMARY KEY,
    message_id BIGINT NOT NULL REFERENCES im_messages(id) ON DELETE CASCADE,
    action     TEXT NOT NULL,
    task_id    BIGINT,
    status     TEXT NOT NULL,
    detail     TEXT NOT NULL DEFAULT '',
    actor      TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_im_actions_created ON im_actions(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_im_actions_task ON im_actions(task_id) WHERE task_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS mcp_discovery_baselines (
    server_id BIGINT PRIMARY KEY REFERENCES mcp_servers(id) ON DELETE CASCADE,
    last_change JSONB
);

CREATE TABLE IF NOT EXISTS company_knowledge_packs (
    id BIGSERIAL PRIMARY KEY,
    company_id BIGINT NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
    pack_key TEXT NOT NULL, version TEXT NOT NULL, name TEXT NOT NULL,
    license TEXT NOT NULL, sources JSONB NOT NULL, sha256 TEXT NOT NULL,
    entry_count INT NOT NULL, status TEXT NOT NULL DEFAULT 'draft'
        CHECK(status IN ('draft','approved','disabled')),
    reviewed_by TEXT NOT NULL DEFAULT '', reviewed_at TIMESTAMPTZ,
    UNIQUE(company_id,pack_key,version)
);
CREATE TABLE IF NOT EXISTS company_knowledge_pack_entries (
    id BIGSERIAL PRIMARY KEY, pack_id BIGINT NOT NULL REFERENCES company_knowledge_packs(id) ON DELETE CASCADE,
    entry_key TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL, source TEXT NOT NULL,
    UNIQUE(pack_id,entry_key)
);

-- =====================================================================
-- 渐进式单漏洞 SRC 报告（任务-报告 -> SRC 报告）
-- =====================================================================
-- 默认不生成：仅当用户在「任务-报告」点击 SRC 报告并确认生成后才写入并派发 src_reporter。
CREATE TABLE IF NOT EXISTS finding_src_reports (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    finding_id      BIGINT NOT NULL REFERENCES findings(id) ON DELETE CASCADE,
    conversation_id BIGINT REFERENCES conversations(id) ON DELETE SET NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending','running','completed','failed','stopped')),
    mcp_server      TEXT NOT NULL DEFAULT '',
    notes           TEXT NOT NULL DEFAULT '',
    report_md       TEXT NOT NULL DEFAULT '',
    screenshots     JSONB NOT NULL DEFAULT '[]'::jsonb,
    snapshot        JSONB NOT NULL DEFAULT '{}'::jsonb,
    error           TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at      TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_finding_src_reports_active
    ON finding_src_reports(task_id, finding_id) WHERE status IN ('pending','running');
CREATE INDEX IF NOT EXISTS idx_finding_src_reports_task_finding
    ON finding_src_reports(task_id, finding_id, id DESC);


-- 疑似诱饵/消耗型蜜罐复核台账（被动流量指纹与行为信号共用）：只做人工复核记录，
-- 不自动停止或降级任务探索；status=suspected 为初始待复核状态。
CREATE TABLE IF NOT EXISTS asset_honeypot_reviews (
    id             BIGSERIAL PRIMARY KEY,
    exploration_id BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    asset_id       BIGINT NOT NULL DEFAULT 0,
    host           TEXT NOT NULL DEFAULT '',
    signal_kind    TEXT NOT NULL,
    evidence       JSONB NOT NULL DEFAULT '{}'::jsonb,
    status         TEXT NOT NULL DEFAULT 'suspected'
                   CHECK (status IN ('suspected','reviewing','confirmed_decoy','dismissed')),
    note           TEXT NOT NULL DEFAULT '',
    created_by     TEXT NOT NULL DEFAULT 'system',
    reviewed_by    TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (exploration_id, asset_id, host, signal_kind)
);
CREATE INDEX IF NOT EXISTS idx_asset_honeypot_reviews_exp_status
    ON asset_honeypot_reviews(exploration_id, status, updated_at DESC);

-- 移动端异步非阻塞人工协助请求（OTP 短信 / 滑块验证码 / 实名与生物识别）：
-- Worker 触发后不暂停整个任务，操作者在「移动端工作台」完成操作并点击解决后，
-- 系统自动打登录快照、提取多账号会话并唤醒黑板中依赖该登录态的 waiting 意图。
CREATE TABLE IF NOT EXISTS mobile_assist_requests (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    intent_id       BIGINT NOT NULL DEFAULT 0,
    device_serial   TEXT NOT NULL DEFAULT '',
    reason          TEXT NOT NULL,
    screen_hash     TEXT NOT NULL DEFAULT '',
    screenshot      TEXT NOT NULL DEFAULT '',
    account_label   TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending','resolved','dismissed')),
    resolution_note TEXT NOT NULL DEFAULT '',
    snapshot_name   TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_mobile_assist_requests_task_status
    ON mobile_assist_requests(task_id, status, created_at DESC);
