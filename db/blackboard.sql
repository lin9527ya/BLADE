ALTER TABLE tool_executions ADD COLUMN IF NOT EXISTS logical_session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tool_executions ADD COLUMN IF NOT EXISTS execution_generation BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tool_executions ADD COLUMN IF NOT EXISTS execution_owner TEXT NOT NULL DEFAULT '';
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS logical_session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS execution_generation BIGINT NOT NULL DEFAULT 0;

-- Graph changes publish only after business writes, in transaction commit order.
CREATE TABLE IF NOT EXISTS blackboard_versions (
 exploration_id BIGINT PRIMARY KEY,
 epoch TEXT NOT NULL DEFAULT md5(random()::text || clock_timestamp()::text),
 revision BIGINT NOT NULL DEFAULT 0,
 event_seq BIGINT NOT NULL DEFAULT 0
);
DO $$ BEGIN
 IF NOT EXISTS (
   SELECT 1 FROM information_schema.columns
   WHERE table_schema = current_schema() AND table_name = 'blackboard_versions' AND column_name = 'event_seq'
 ) THEN
   ALTER TABLE blackboard_versions ADD COLUMN event_seq BIGINT NOT NULL DEFAULT 0;
   UPDATE blackboard_versions SET event_seq=revision WHERE event_seq=0 AND revision>0;
 END IF;
END $$;
CREATE TABLE IF NOT EXISTS observer_watermarks (
 exploration_id BIGINT NOT NULL,
 stream TEXT NOT NULL,
 last_seq BIGINT NOT NULL DEFAULT 0,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY (exploration_id, stream)
);
CREATE TABLE IF NOT EXISTS blackboard_operations (
 id TEXT PRIMARY KEY, exploration_id BIGINT NOT NULL, reason_code TEXT NOT NULL,
 detail TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_blackboard_operations_created ON blackboard_operations(created_at);
CREATE TABLE IF NOT EXISTS blackboard_outbox (
 id BIGSERIAL PRIMARY KEY, transaction_id BIGINT NOT NULL,
 exploration_id BIGINT NOT NULL, entity TEXT NOT NULL, object_key TEXT NOT NULL,
 operation TEXT NOT NULL, node_id BIGINT, src_id BIGINT, dst_id BIGINT, relation TEXT,
 old_state TEXT, new_state TEXT, content_version BIGINT,
 changed_fields TEXT[] NOT NULL DEFAULT '{}', operation_id TEXT, reason_code TEXT
);
CREATE INDEX IF NOT EXISTS idx_blackboard_outbox_tx ON blackboard_outbox(transaction_id,exploration_id,id);
CREATE INDEX IF NOT EXISTS idx_blackboard_outbox_exp ON blackboard_outbox(exploration_id);
CREATE TABLE IF NOT EXISTS blackboard_events (
 exploration_id BIGINT NOT NULL, seq BIGINT NOT NULL, epoch TEXT NOT NULL,
 revision BIGINT,
 entity TEXT NOT NULL, object_key TEXT NOT NULL, operation TEXT NOT NULL,
 node_id BIGINT, src_id BIGINT, dst_id BIGINT, relation TEXT,
 old_state TEXT, new_state TEXT, content_version BIGINT,
 changed_fields TEXT[] NOT NULL DEFAULT '{}', operation_id TEXT, reason_code TEXT,
 semantic_diff JSONB NOT NULL DEFAULT '{}',
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY(exploration_id,seq)
);
CREATE INDEX IF NOT EXISTS idx_blackboard_events_created ON blackboard_events(created_at);
CREATE INDEX IF NOT EXISTS idx_blackboard_events_exp_epoch_seq ON blackboard_events(exploration_id,epoch,seq);
ALTER TABLE blackboard_outbox ADD COLUMN IF NOT EXISTS semantic_diff JSONB NOT NULL DEFAULT '{}';
ALTER TABLE blackboard_events ADD COLUMN IF NOT EXISTS semantic_diff JSONB NOT NULL DEFAULT '{}';
DO $$ BEGIN
 IF NOT EXISTS (
   SELECT 1 FROM information_schema.columns
   WHERE table_schema = current_schema() AND table_name = 'blackboard_events' AND column_name = 'revision'
 ) THEN
   ALTER TABLE blackboard_events ADD COLUMN revision BIGINT;
   UPDATE blackboard_events SET revision=seq WHERE revision IS NULL;
 END IF;
END $$;
INSERT INTO blackboard_versions(exploration_id) SELECT id FROM explorations ON CONFLICT DO NOTHING;

CREATE OR REPLACE FUNCTION blackboard_init_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO blackboard_versions(exploration_id) VALUES(NEW.id) ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
DO $$ BEGIN
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='trg_blackboard_init' AND tgrelid='explorations'::regclass) THEN
   CREATE TRIGGER trg_blackboard_init AFTER INSERT ON explorations FOR EACH ROW EXECUTE FUNCTION blackboard_init_version();
 END IF;
END $$;

-- Automatically drop un-FK'd blackboard journal/version/watermark/artifact state
-- whenever an exploration is deleted (even outside DeleteTask) so orphan rows
-- cannot accumulate across long-running deployments or test suites.
CREATE OR REPLACE FUNCTION blackboard_cleanup_exploration() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM blackboard_outbox WHERE exploration_id = OLD.id;
 DELETE FROM blackboard_events WHERE exploration_id = OLD.id;
 DELETE FROM blackboard_operations WHERE exploration_id = OLD.id;
 DELETE FROM blackboard_versions WHERE exploration_id = OLD.id;
 DELETE FROM observer_watermarks WHERE exploration_id = OLD.id;
 IF to_regclass('content_artifacts') IS NOT NULL THEN
   DELETE FROM content_artifacts WHERE exploration_id = OLD.id;
 END IF;
 RETURN OLD;
END $$;
DO $$ BEGIN
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='trg_blackboard_cleanup_exploration' AND tgrelid='explorations'::regclass) THEN
   CREATE TRIGGER trg_blackboard_cleanup_exploration AFTER DELETE ON explorations FOR EACH ROW EXECUTE FUNCTION blackboard_cleanup_exploration();
 END IF;
END $$;

-- Route child deletions before their parent disappears. No body or credential is duplicated.
DO $$ BEGIN
 IF NOT EXISTS (
   SELECT 1 FROM information_schema.columns
   WHERE table_schema = current_schema() AND table_name = 'exploration_anchors' AND column_name = 'exploration_id'
 ) THEN
   ALTER TABLE exploration_anchors ADD COLUMN exploration_id BIGINT;
   UPDATE exploration_anchors a SET exploration_id=n.exploration_id FROM exploration_nodes n WHERE a.node_id=n.id AND a.exploration_id IS NULL;
 END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_expanchors_exp ON exploration_anchors(exploration_id);
DO $$ BEGIN
 IF NOT EXISTS (
   SELECT 1 FROM information_schema.columns
   WHERE table_schema = current_schema() AND table_name = 'findings' AND column_name = 'exploration_id'
 ) THEN
   ALTER TABLE findings ADD COLUMN exploration_id BIGINT;
   UPDATE findings f SET exploration_id=t.exploration_id FROM tasks t WHERE f.task_id=t.id AND f.exploration_id IS NULL;
   UPDATE findings f SET exploration_id=n.exploration_id FROM exploration_nodes n WHERE f.node_id=n.id AND f.exploration_id IS NULL;
 END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_findings_exp ON findings(exploration_id);
DO $$ BEGIN
 IF NOT EXISTS (
   SELECT 1 FROM information_schema.columns
   WHERE table_schema = current_schema() AND table_name = 'finding_traffic_bindings' AND column_name = 'exploration_id'
 ) THEN
   ALTER TABLE finding_traffic_bindings ADD COLUMN exploration_id BIGINT;
   UPDATE finding_traffic_bindings b SET exploration_id=f.exploration_id FROM findings f WHERE b.finding_id=f.id AND b.exploration_id IS NULL;
 END IF;
END $$;

CREATE OR REPLACE FUNCTION blackboard_route() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='exploration_anchors' THEN
   SELECT exploration_id INTO NEW.exploration_id FROM exploration_nodes WHERE id=NEW.node_id;
 ELSIF TG_TABLE_NAME='findings' THEN
   IF NEW.task_id IS NOT NULL THEN SELECT exploration_id INTO NEW.exploration_id FROM tasks WHERE id=NEW.task_id;
   ELSIF NEW.node_id IS NOT NULL THEN SELECT exploration_id INTO NEW.exploration_id FROM exploration_nodes WHERE id=NEW.node_id;
   END IF;
 ELSIF TG_TABLE_NAME='finding_traffic_bindings' THEN
   SELECT exploration_id INTO NEW.exploration_id FROM findings WHERE id=NEW.finding_id;
 END IF;
 RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION blackboard_semantic_diff(oldp JSONB, newp JSONB) RETURNS JSONB LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE k TEXT; ov JSONB; nv JSONB; out JSONB='{}'::jsonb;
BEGIN
 oldp=COALESCE(oldp,'{}'::jsonb); newp=COALESCE(newp,'{}'::jsonb);
 -- Only safe, decision-relevant semantic fields. Full payload/evidence bodies
 -- stay out of the event log so secrets and large outputs are not duplicated.
 FOREACH k IN ARRAY ARRAY['summary','confidence','polarity','route','goal_id','vulnclass','severity','schema_version'] LOOP
   ov=oldp->k; nv=newp->k;
   IF ov IS DISTINCT FROM nv AND nv IS NOT NULL AND nv<>'null'::jsonb THEN
     IF jsonb_typeof(nv)='string' THEN nv=to_jsonb(left(nv#>>'{}',240)); END IF;
     IF jsonb_typeof(ov)='string' THEN ov=to_jsonb(left(ov#>>'{}',240)); END IF;
     out=out||jsonb_build_object(k,jsonb_build_object('old',ov,'new',nv));
   END IF;
 END LOOP;
 RETURN out;
END $$;

CREATE OR REPLACE FUNCTION blackboard_merge_semantic_diff(diffs JSONB[]) RETURNS JSONB LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE d JSONB; k TEXT; entry JSONB; cur JSONB; out JSONB='{}'::jsonb;
BEGIN
 -- Diffs arrive in write order: keep the first observed old value and the
 -- latest new value for each field, matching coalesced old_state/new_state.
 FOREACH d IN ARRAY diffs LOOP
   IF d IS NULL OR d='{}'::jsonb THEN CONTINUE; END IF;
   FOR k IN SELECT jsonb_object_keys(d) LOOP
     entry=d->k;
     cur=out->k;
     IF cur IS NULL THEN cur='{}'::jsonb; END IF;
     IF NOT (cur ? 'old') THEN cur=jsonb_build_object('old',entry->'old'); END IF;
     cur=cur||jsonb_build_object('new',entry->'new');
     out=out||jsonb_build_object(k,cur);
   END LOOP;
 END LOOP;
 RETURN out;
END $$;

CREATE OR REPLACE FUNCTION blackboard_capture() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE before_row JSONB; after_row JSONB; r JSONB; old_exp BIGINT; new_exp BIGINT; e BIGINT;
 entity_kind TEXT; obj TEXT; n BIGINT; src BIGINT; dst BIGINT; rel TEXT; fields TEXT[]; sem JSONB;
BEGIN
 IF current_setting('blade.graph_migration',true)='on' THEN RETURN NULL; END IF;
 IF current_setting('blade.writer_protocol',true) IS DISTINCT FROM '2' THEN
   RAISE EXCEPTION 'blackboard writer protocol 2 required; stop old writers before upgrading' USING ERRCODE='55000';
 END IF;
 IF current_setting('blade.graph_tx_sealed',true)='on' THEN
   RAISE EXCEPTION 'graph transaction already published; no writes after deferred flush' USING ERRCODE='55000';
 END IF;
 IF TG_OP<>'INSERT' THEN before_row=to_jsonb(OLD); END IF;
 IF TG_OP<>'DELETE' THEN after_row=to_jsonb(NEW); END IF;
 IF TG_OP='UPDATE' AND (before_row - ARRAY['updated_at','heartbeat_at','lease_expires_at','cold_since_round']) = (after_row - ARRAY['updated_at','heartbeat_at','lease_expires_at','cold_since_round']) THEN RETURN NULL; END IF;
 r=COALESCE(after_row,before_row);
 old_exp=NULLIF(before_row->>'exploration_id','')::bigint;
 new_exp=NULLIF(after_row->>'exploration_id','')::bigint;
 IF TG_TABLE_NAME='explorations' THEN old_exp=NULLIF(before_row->>'id','')::bigint;new_exp=NULLIF(after_row->>'id','')::bigint; END IF;
 entity_kind=CASE TG_TABLE_NAME WHEN 'exploration_nodes' THEN 'node' WHEN 'exploration_edges' THEN 'edge' WHEN 'exploration_anchors' THEN 'anchor' WHEN 'findings' THEN 'finding' WHEN 'finding_traffic_bindings' THEN 'evidence_binding' WHEN 'completion_waivers' THEN 'waiver' WHEN 'task_constraints' THEN 'constraint' ELSE 'exploration' END;
 n=CASE WHEN entity_kind='node' THEN (r->>'id')::bigint ELSE NULLIF(r->>'node_id','')::bigint END;
 src=NULLIF(r->>'src_id','')::bigint;dst=NULLIF(r->>'dst_id','')::bigint;rel=r->>'rel';
 obj=CASE WHEN entity_kind='edge' THEN src::text||':'||rel||':'||dst::text WHEN entity_kind='anchor' THEN n::text||':'||(r->>'asset_id') ELSE COALESCE(r->>'id','') END;
 SELECT COALESCE(array_agg(k),'{}') INTO fields FROM unnest(ARRAY['payload','state','priority','owner','semantic_outcome','semantic_note','delete_reason','content_version','attrs','status','confidence','evidence_version','report_evidence_version','role','position','asset_ids','logical_session_id','execution_generation']) AS k WHERE before_row->k IS DISTINCT FROM after_row->k;
 sem=CASE WHEN entity_kind='node' THEN blackboard_semantic_diff(before_row->'payload',after_row->'payload') ELSE '{}'::jsonb END;
 FOR e IN SELECT DISTINCT exp FROM unnest(ARRAY[old_exp,new_exp]) AS exp WHERE exp IS NOT NULL LOOP
   INSERT INTO blackboard_outbox(transaction_id,exploration_id,entity,object_key,operation,node_id,src_id,dst_id,relation,old_state,new_state,content_version,changed_fields,operation_id,reason_code,semantic_diff)
   VALUES(txid_current(),e,entity_kind,obj,lower(TG_OP),n,src,dst,rel,before_row->>'state',after_row->>'state',NULLIF(r->>'content_version','')::bigint,fields,NULLIF(current_setting('blade.graph_operation',true),''),NULLIF(current_setting('blade.graph_reason',true),''),sem);
 END LOOP;
 RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION blackboard_flush() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE e BIGINT; v BIGINT; ep TEXT; g BIGINT; base BIGINT;
BEGIN
 IF NOT EXISTS(SELECT 1 FROM blackboard_outbox WHERE transaction_id=txid_current()) THEN RETURN NULL; END IF;
 -- All tasks in one transaction take version locks in the same order, after business locks.
 -- Skip explorations already deleted in this transaction so deferred flush never
 -- resurrects orphan blackboard_versions or dumps delete-events into blackboard_events.
 FOR e IN SELECT DISTINCT o.exploration_id FROM blackboard_outbox o
          WHERE o.transaction_id=txid_current()
            AND EXISTS (SELECT 1 FROM explorations ex WHERE ex.id = o.exploration_id)
          ORDER BY o.exploration_id LOOP
   INSERT INTO blackboard_versions(exploration_id) VALUES(e) ON CONFLICT DO NOTHING;
   PERFORM 1 FROM blackboard_versions WHERE exploration_id=e FOR UPDATE;
 END LOOP;
 -- Coalesce every object touched in this transaction in one set-based pass
 -- (no per-row PL/pgSQL loop or correlated subquery) to minimize version lock hold time.
 FOR e IN SELECT DISTINCT o.exploration_id FROM blackboard_outbox o
          WHERE o.transaction_id=txid_current()
            AND EXISTS (SELECT 1 FROM explorations ex WHERE ex.id = o.exploration_id)
          ORDER BY o.exploration_id LOOP
   SELECT count(*) INTO g FROM (
     SELECT o.entity, o.object_key
     FROM blackboard_outbox o
     WHERE o.transaction_id=txid_current() AND o.exploration_id=e
     GROUP BY o.entity, o.object_key
     HAVING NOT ((array_agg(o.operation ORDER BY o.id))[1]='insert' AND (array_agg(o.operation ORDER BY o.id DESC))[1]='delete')
   ) c;
   IF g=0 THEN CONTINUE; END IF;
   UPDATE blackboard_versions SET revision=revision+1, event_seq=event_seq+g WHERE exploration_id=e RETURNING revision, event_seq-g, epoch INTO v, base, ep;
   INSERT INTO blackboard_events(exploration_id,seq,epoch,revision,entity,object_key,operation,node_id,src_id,dst_id,relation,old_state,new_state,content_version,changed_fields,operation_id,reason_code,semantic_diff)
   WITH raw AS (
     SELECT * FROM blackboard_outbox
     WHERE transaction_id=txid_current() AND exploration_id=e
   ),
   fields_agg AS (
     SELECT r.entity, r.object_key, array_agg(DISTINCT u.fld ORDER BY u.fld) AS changed_fields
     FROM raw r, LATERAL unnest(r.changed_fields) AS u(fld)
     GROUP BY r.entity, r.object_key
   ),
   coalesced AS (
     SELECT r.entity, r.object_key, min(r.id) AS first_id,
       (array_agg(r.operation ORDER BY r.id))[1] AS first_op,
       (array_agg(r.operation ORDER BY r.id DESC))[1] AS last_op,
       (array_agg(r.node_id ORDER BY r.id DESC) FILTER (WHERE r.node_id IS NOT NULL))[1] AS node_id,
       (array_agg(r.src_id ORDER BY r.id DESC) FILTER (WHERE r.src_id IS NOT NULL))[1] AS src_id,
       (array_agg(r.dst_id ORDER BY r.id DESC) FILTER (WHERE r.dst_id IS NOT NULL))[1] AS dst_id,
       (array_agg(r.relation ORDER BY r.id DESC) FILTER (WHERE r.relation IS NOT NULL))[1] AS relation,
       (array_agg(r.old_state ORDER BY r.id))[1] AS old_state,
       (array_agg(r.new_state ORDER BY r.id DESC))[1] AS new_state,
       (array_agg(r.content_version ORDER BY r.id DESC) FILTER (WHERE r.content_version IS NOT NULL))[1] AS content_version,
       (array_agg(r.operation_id ORDER BY r.id DESC) FILTER (WHERE r.operation_id IS NOT NULL))[1] AS operation_id,
       (array_agg(r.reason_code ORDER BY r.id DESC) FILTER (WHERE r.reason_code IS NOT NULL))[1] AS reason_code,
       COALESCE(blackboard_merge_semantic_diff(array_agg(r.semantic_diff ORDER BY r.id)), '{}'::jsonb) AS semantic_diff
     FROM raw r
     GROUP BY r.entity, r.object_key
   )
   SELECT e, base + row_number() OVER (ORDER BY s.first_id), ep, v,
     s.entity, s.object_key,
     CASE WHEN s.last_op='delete' THEN 'delete' WHEN s.first_op='insert' THEN 'insert' ELSE s.last_op END,
     s.node_id, s.src_id, s.dst_id, s.relation, s.old_state, s.new_state, s.content_version,
     COALESCE(f.changed_fields, '{}'::text[]),
     s.operation_id, s.reason_code, s.semantic_diff
   FROM coalesced s
   LEFT JOIN fields_agg f ON f.entity=s.entity AND f.object_key=s.object_key
   WHERE NOT (s.first_op='insert' AND s.last_op='delete')
   ORDER BY s.first_id;
 END LOOP;
 DELETE FROM blackboard_outbox WHERE transaction_id=txid_current();
 PERFORM set_config('blade.graph_tx_sealed','on',true);
 RETURN NULL;
END $$;

DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['exploration_anchors','findings','finding_traffic_bindings'] LOOP
   IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='trg_blackboard_route' AND tgrelid=t::regclass) THEN
     EXECUTE format('CREATE TRIGGER trg_blackboard_route BEFORE INSERT OR UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION blackboard_route()',t);
   END IF;
 END LOOP;
 -- Hot tables (exploration_nodes, findings) use split INSERT/DELETE + guarded UPDATE WHEN triggers
 -- so heartbeats, lease renewals, cold_since_round, and report_patrol_at never invoke to_jsonb().
 DROP TRIGGER IF EXISTS trg_blackboard_capture ON exploration_nodes;
 DROP TRIGGER IF EXISTS trg_blackboard_capture_insdel ON exploration_nodes;
 DROP TRIGGER IF EXISTS trg_blackboard_capture_upd ON exploration_nodes;
 CREATE TRIGGER trg_blackboard_capture_insdel
   AFTER INSERT OR DELETE ON exploration_nodes
   FOR EACH ROW EXECUTE FUNCTION blackboard_capture();
 CREATE TRIGGER trg_blackboard_capture_upd
   AFTER UPDATE ON exploration_nodes
   FOR EACH ROW WHEN (
     OLD.payload IS DISTINCT FROM NEW.payload OR
     OLD.state IS DISTINCT FROM NEW.state OR
     OLD.priority IS DISTINCT FROM NEW.priority OR
     OLD.owner IS DISTINCT FROM NEW.owner OR
     OLD.semantic_outcome IS DISTINCT FROM NEW.semantic_outcome OR
     OLD.semantic_note IS DISTINCT FROM NEW.semantic_note OR
     OLD.delete_reason IS DISTINCT FROM NEW.delete_reason OR
     OLD.content_version IS DISTINCT FROM NEW.content_version OR
     OLD.logical_session_id IS DISTINCT FROM NEW.logical_session_id OR
     OLD.execution_generation IS DISTINCT FROM NEW.execution_generation OR
     OLD.exploration_id IS DISTINCT FROM NEW.exploration_id
   ) EXECUTE FUNCTION blackboard_capture();

 DROP TRIGGER IF EXISTS trg_blackboard_capture ON findings;
 DROP TRIGGER IF EXISTS trg_blackboard_capture_insdel ON findings;
 DROP TRIGGER IF EXISTS trg_blackboard_capture_upd ON findings;
 CREATE TRIGGER trg_blackboard_capture_insdel
   AFTER INSERT OR DELETE ON findings
   FOR EACH ROW EXECUTE FUNCTION blackboard_capture();
 CREATE TRIGGER trg_blackboard_capture_upd
   AFTER UPDATE ON findings
   FOR EACH ROW WHEN (
     OLD.status IS DISTINCT FROM NEW.status OR
     OLD.severity IS DISTINCT FROM NEW.severity OR
     OLD.confidence IS DISTINCT FROM NEW.confidence OR
     OLD.evidence_version IS DISTINCT FROM NEW.evidence_version OR
     OLD.report_evidence_version IS DISTINCT FROM NEW.report_evidence_version OR
     OLD.node_id IS DISTINCT FROM NEW.node_id OR
     OLD.exploration_id IS DISTINCT FROM NEW.exploration_id OR
     OLD.asset_ids IS DISTINCT FROM NEW.asset_ids OR
     OLD.name IS DISTINCT FROM NEW.name OR
     OLD.summary IS DISTINCT FROM NEW.summary OR
     OLD.evidence IS DISTINCT FROM NEW.evidence OR
     OLD.report IS DISTINCT FROM NEW.report
   ) EXECUTE FUNCTION blackboard_capture();

 FOREACH t IN ARRAY ARRAY['explorations','exploration_edges','exploration_anchors','finding_traffic_bindings','completion_waivers','task_constraints'] LOOP
   IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='trg_blackboard_capture' AND tgrelid=t::regclass) THEN
     EXECUTE format('CREATE TRIGGER trg_blackboard_capture AFTER INSERT OR UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION blackboard_capture()',t);
   END IF;
 END LOOP;
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='trg_blackboard_flush' AND tgrelid='blackboard_outbox'::regclass) THEN
   CREATE CONSTRAINT TRIGGER trg_blackboard_flush AFTER INSERT ON blackboard_outbox DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION blackboard_flush();
 END IF;
END $$;

CREATE OR REPLACE FUNCTION blackboard_time(value TEXT) RETURNS timestamptz LANGUAGE plpgsql STABLE AS $$
BEGIN RETURN value::timestamptz; EXCEPTION WHEN OTHERS THEN RETURN NULL; END $$;

CREATE OR REPLACE FUNCTION blackboard_requirement_matches_at(p JSONB,st TEXT,kind TEXT,r JSONB,fallback_observed timestamptz) RETURNS boolean LANGUAGE plpgsql STABLE AS $$
DECLARE observed timestamptz; deadline timestamptz; target JSONB; age BIGINT;
BEGIN
 IF r->>'type' IN ('fact','capability') AND kind='fact' AND st<>'confirmed' THEN RETURN false; END IF;
 -- inferred facts are clues, not proved observations: they may be shown to the
 -- planner but must not satisfy a dormant branch's prerequisites.
 IF kind='fact' AND COALESCE(p->>'confidence','')='inferred' THEN RETURN false; END IF;
 IF kind IN ('credential','foothold') AND st<>'active' THEN RETURN false; END IF;
 IF r->>'type'='capability' AND kind='fact' AND p->>'polarity' IS DISTINCT FROM 'positive' THEN RETURN false; END IF;
 IF COALESCE(r->>'polarity','any')<>'any' AND COALESCE(p->>'polarity','')<>r->>'polarity' THEN RETURN false; END IF;
 observed=COALESCE(blackboard_time(p->'evidence_meta'->>'observed_at'), fallback_observed);
 deadline=blackboard_time(p->'evidence_meta'->>'valid_until');
 IF deadline IS NOT NULL AND deadline<=now() THEN RETURN false; END IF;
 IF COALESCE(r->>'max_age_seconds','') ~ '^[0-9]+$' THEN
   age=(r->>'max_age_seconds')::bigint;
   IF age>0 AND NOT (r->>'type'='credential' AND COALESCE(r->>'verification','false')='true') AND (observed IS NULL OR observed<now()-(age*interval '1 second')) THEN RETURN false; END IF;
 END IF;
 IF r->>'type'='credential' AND r->>'verification'='true' THEN
   FOR target IN SELECT * FROM jsonb_array_elements(CASE WHEN jsonb_typeof(p->'targets')='array' THEN p->'targets' ELSE '[]'::jsonb END) LOOP
     IF target->>'host'=r->>'target' AND target->>'verified'='true' AND (NOT (target ? 'valid_until') OR target->>'valid_until'='' OR blackboard_time(target->>'valid_until')>now()) THEN
       IF COALESCE(r->>'max_age_seconds','0')='0' OR (target ? 'observed_at' AND blackboard_time(target->>'observed_at')>now()-((r->>'max_age_seconds')::bigint*interval '1 second')) THEN RETURN true; END IF;
     END IF;
   END LOOP;
   RETURN false;
 END IF;
 RETURN true;
EXCEPTION WHEN invalid_text_representation OR numeric_value_out_of_range THEN RETURN false;
END $$;

CREATE OR REPLACE FUNCTION blackboard_requirement_matches(p JSONB,st TEXT,kind TEXT,r JSONB) RETURNS boolean LANGUAGE SQL STABLE AS $$
  SELECT blackboard_requirement_matches_at(p, st, kind, r, NULL)
$$;

CREATE OR REPLACE FUNCTION blackboard_requirement_issues(p JSONB,exp BIGINT) RETURNS JSONB LANGUAGE plpgsql STABLE AS $$
DECLARE r JSONB; ok BOOLEAN; issues JSONB='[]'::jsonb; ordinal INT=0;
BEGIN
 IF NOT (p ? 'requires') THEN RETURN issues; END IF;
 IF jsonb_typeof(p->'requires')<>'array' THEN RETURN '["invalid_requires"]'::jsonb; END IF;
 FOR r IN SELECT * FROM jsonb_array_elements(p->'requires') LOOP
   ordinal=ordinal+1;
   IF jsonb_typeof(r)<>'object' OR COALESCE(r->>'type','') NOT IN ('fact','capability','credential')
     OR (r ? 'node_id' AND COALESCE(r->>'node_id','') !~ '^[1-9][0-9]{0,17}$')
     OR (NOT (r ? 'node_id') AND COALESCE(r->>'key','')='')
     OR (r ? 'max_age_seconds' AND (COALESCE(r->>'max_age_seconds','') !~ '^[0-9]{1,8}$' OR (r->>'max_age_seconds')::numeric>31536000))
     OR (r ? 'verification' AND r->>'verification' NOT IN ('true','false'))
     OR (r->>'verification'='true' AND (r->>'type'<>'credential' OR COALESCE(r->>'target','')='')) THEN
      issues=issues||jsonb_build_array(jsonb_build_object('index',ordinal,'reason','invalid_requirement'));CONTINUE;
   END IF;
   SELECT EXISTS(SELECT 1 FROM exploration_nodes n
      WHERE n.exploration_id=exp
      AND ((r->>'type'='fact' AND n.kind='fact') OR (r->>'type'='capability' AND n.kind IN ('fact','foothold','credential')) OR (r->>'type'='credential' AND n.kind='credential'))
      AND ((COALESCE(r->>'node_id','') ~ '^[0-9]+$' AND n.id=(r->>'node_id')::bigint)
        OR (NOT (r ? 'node_id') AND COALESCE(r->>'key','')<>'' AND (n.payload->'evidence_meta'->>'claim_key'=r->>'key' OR n.payload->'enables' ? (r->>'key'))))
      AND NOT EXISTS(SELECT 1 FROM exploration_edges e WHERE e.exploration_id=exp AND ((e.rel='supersedes' AND e.dst_id=n.id) OR (e.rel='contradicts' AND (e.src_id=n.id OR e.dst_id=n.id))))
      AND blackboard_requirement_matches_at(n.payload,n.state,n.kind,r,n.created_at)) INTO ok;
   IF NOT ok THEN issues=issues||jsonb_build_array(jsonb_build_object('index',ordinal,'type',r->>'type','node_id',r->>'node_id','key',r->>'key','reason','missing_stale_unverified_or_contested')); END IF;
 END LOOP;
 RETURN issues;
EXCEPTION WHEN invalid_text_representation OR numeric_value_out_of_range THEN RETURN '["invalid_requires"]'::jsonb;
END $$;
CREATE OR REPLACE FUNCTION blackboard_intent_ready(p JSONB,exp BIGINT) RETURNS boolean LANGUAGE SQL STABLE AS $$ SELECT jsonb_array_length(blackboard_requirement_issues(p,exp))=0 $$;

-- =====================================================================
-- 凭据目标投影（P0）：payload.targets 的索引副本
--
-- 权威数据仍然是 exploration_nodes.payload->'targets'；这张表只解决
-- "按 host/service/verified/过期时间检索凭据"无法给 JSONB 数组建索引的问题。
-- 节点增删改由下面的触发器同步，启动时对历史节点做一次幂等回填。
-- =====================================================================
CREATE TABLE IF NOT EXISTS credential_targets (
    node_id          BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    exploration_id   BIGINT NOT NULL,
    node_state       TEXT NOT NULL DEFAULT '',
    ordinal          INT NOT NULL,
    host             TEXT NOT NULL DEFAULT '',
    port             INT NOT NULL DEFAULT 0,
    service          TEXT NOT NULL DEFAULT '',
    protocol         TEXT NOT NULL DEFAULT '',
    verified         BOOLEAN NOT NULL DEFAULT false,
    validation_status TEXT NOT NULL DEFAULT '',
    observed_at      TIMESTAMPTZ,
    valid_until      TIMESTAMPTZ,
    PRIMARY KEY (node_id, ordinal)
);
CREATE INDEX IF NOT EXISTS idx_cred_targets_host
    ON credential_targets(lower(host));
CREATE INDEX IF NOT EXISTS idx_cred_targets_service
    ON credential_targets(service);
CREATE INDEX IF NOT EXISTS idx_cred_targets_verified
    ON credential_targets(verified) WHERE verified;
CREATE INDEX IF NOT EXISTS idx_cred_targets_expiry
    ON credential_targets(valid_until) WHERE valid_until IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_cred_targets_exp
    ON credential_targets(exploration_id);

CREATE OR REPLACE FUNCTION credential_targets_sync() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE elem JSONB; ord INT := 0;
BEGIN
  IF NEW.kind <> 'credential' THEN RETURN NULL; END IF;
  DELETE FROM credential_targets WHERE node_id = NEW.id;
  IF jsonb_typeof(NEW.payload->'targets') <> 'array' THEN RETURN NULL; END IF;
  FOR elem IN SELECT * FROM jsonb_array_elements(NEW.payload->'targets') LOOP
    IF jsonb_typeof(elem) <> 'object' THEN CONTINUE; END IF;
    ord := ord + 1;
    INSERT INTO credential_targets(
      node_id, exploration_id, node_state, ordinal, host, port, service, protocol,
      verified, validation_status, observed_at, valid_until)
    VALUES (
      NEW.id, NEW.exploration_id, NEW.state, ord,
      lower(COALESCE(elem->>'host','')),
      CASE WHEN COALESCE(elem->>'port','') ~ '^[0-9]{1,5}$' THEN (elem->>'port')::int ELSE 0 END,
      lower(COALESCE(elem->>'service','')),
      lower(COALESCE(elem->>'protocol','')),
      CASE WHEN lower(COALESCE(elem->>'verified','')) IN ('true','false') THEN (lower(elem->>'verified'))::boolean ELSE false END,
      COALESCE(elem->>'validation_status',''),
      blackboard_time(elem->>'observed_at'),
      blackboard_time(elem->>'valid_until'));
  END LOOP;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS trg_credential_targets_sync ON exploration_nodes;
CREATE TRIGGER trg_credential_targets_sync
AFTER INSERT OR UPDATE OF payload, state, kind ON exploration_nodes
FOR EACH ROW EXECUTE FUNCTION credential_targets_sync();

-- 历史回填：只补还没有投影的节点，避免每次启动重写仍活跃的凭据。
INSERT INTO credential_targets(
  node_id, exploration_id, node_state, ordinal, host, port, service, protocol,
  verified, validation_status, observed_at, valid_until)
SELECT n.id, n.exploration_id, n.state, t.ord,
       lower(COALESCE(t.elem->>'host','')),
       CASE WHEN COALESCE(t.elem->>'port','') ~ '^[0-9]{1,5}$' THEN (t.elem->>'port')::int ELSE 0 END,
       lower(COALESCE(t.elem->>'service','')),
       lower(COALESCE(t.elem->>'protocol','')),
       CASE WHEN lower(COALESCE(t.elem->>'verified','')) IN ('true','false') THEN (lower(t.elem->>'verified'))::boolean ELSE false END,
       COALESCE(t.elem->>'validation_status',''),
       blackboard_time(t.elem->>'observed_at'),
       blackboard_time(t.elem->>'valid_until')
FROM exploration_nodes n
CROSS JOIN LATERAL jsonb_array_elements(
  CASE WHEN jsonb_typeof(n.payload->'targets')='array' THEN n.payload->'targets' ELSE '[]'::jsonb END
) WITH ORDINALITY AS t(elem, ord)
WHERE n.kind='credential' AND jsonb_typeof(t.elem)='object'
  AND NOT EXISTS (SELECT 1 FROM credential_targets ct WHERE ct.node_id=n.id)
ON CONFLICT (node_id, ordinal) DO NOTHING;

-- The human review baseline follows the goal. Evidence and source IDs are
-- historical references and must survive deletion of the referenced rows.
ALTER TABLE exploration_nodes ADD COLUMN IF NOT EXISTS proof_material_version BIGINT NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS goal_proof_refs (
    goal_id BIGINT NOT NULL REFERENCES exploration_nodes(id) ON DELETE CASCADE,
    goal_version INT NOT NULL,
    evidence_id BIGINT NOT NULL,
    source_exploration_id BIGINT,
    evidence_kind TEXT,
    proved_at TIMESTAMPTZ,
    material_version BIGINT,
    finding_id BIGINT,
    finding_version BIGINT,
    finding_status TEXT,
    PRIMARY KEY (goal_id, goal_version, evidence_id)
);
ALTER TABLE goal_proof_refs ADD COLUMN IF NOT EXISTS hide_reason BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE goal_proof_refs ADD COLUMN IF NOT EXISTS external BOOLEAN NOT NULL DEFAULT false;

-- A rationale may quote the evidence verbatim. Apply this at proof time and
-- on display so revising the evidence cannot expose the original material.
CREATE OR REPLACE FUNCTION goal_review_reason_visible(kind TEXT, reason TEXT, payload JSONB, finding_evidence TEXT)
RETURNS BOOLEAN LANGUAGE sql IMMUTABLE AS $$
    SELECT kind IN ('fact','finding') AND NOT EXISTS (
        SELECT 1 FROM (VALUES (finding_evidence), (payload->>'evidence'), (payload->>'value'),
                              (payload->>'password'), (payload->>'secret'), (payload->>'token')) fields(body)
        WHERE body <> '' AND strpos(reason,body) > 0
    )
$$;

CREATE OR REPLACE FUNCTION bump_proof_material_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.proof_material_version := OLD.proof_material_version + 1;
    RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS trg_proof_material_version ON exploration_nodes;
CREATE TRIGGER trg_proof_material_version BEFORE UPDATE OF payload, state ON exploration_nodes
FOR EACH ROW WHEN (NEW.kind IN ('fact','finding','credential','foothold')
    AND (OLD.payload IS DISTINCT FROM NEW.payload OR OLD.state IS DISTINCT FROM NEW.state))
EXECUTE FUNCTION bump_proof_material_version();

-- A legacy citation has no proof-time baseline, even if the evidence still exists.
CREATE OR REPLACE FUNCTION backfill_goal_proof_refs(board BIGINT) RETURNS void LANGUAGE sql AS $$
    INSERT INTO goal_proof_refs(goal_id, goal_version, evidence_id, source_exploration_id, evidence_kind, proved_at)
    SELECT g.id, g.content_version, e.src_id, n.exploration_id, n.kind, blackboard_time(e.attrs->>'proved_at')
    FROM exploration_nodes g JOIN exploration_edges e ON e.exploration_id=g.exploration_id
        AND e.dst_id=g.id AND e.rel='proves'
    JOIN exploration_nodes n ON n.id=e.src_id
    WHERE g.kind='goal' AND g.state='met' AND (board IS NULL OR g.exploration_id=board)
    ON CONFLICT DO NOTHING;

    INSERT INTO goal_proof_refs(goal_id, goal_version, evidence_id, source_exploration_id, evidence_kind, proved_at)
    SELECT g.id, g.content_version, original.id, n.exploration_id, n.kind, blackboard_time(g.payload->>'proved_at')
    FROM exploration_nodes g
    CROSS JOIN LATERAL (SELECT CASE WHEN g.payload->>'proved_by_evidence_id' ~ '^[1-9][0-9]{0,18}$'
        THEN CASE WHEN (g.payload->>'proved_by_evidence_id')::numeric <= 9223372036854775807
                  THEN (g.payload->>'proved_by_evidence_id')::bigint END END AS id) original
    LEFT JOIN exploration_nodes n ON n.id=original.id
    WHERE g.kind='goal' AND g.state='met' AND original.id IS NOT NULL AND (board IS NULL OR g.exploration_id=board)
    ON CONFLICT DO NOTHING;
$$;

DO $$ BEGIN
    INSERT INTO settings(key,value) VALUES ('goal_proof_refs_backfilled_v1','true') ON CONFLICT DO NOTHING;
    IF FOUND THEN PERFORM backfill_goal_proof_refs(NULL); END IF;
END $$;

-- Both the human overview and its paginated details use the same visibility
-- and comparison rules. The projection includes no evidence payload.
DROP VIEW IF EXISTS goal_proof_review;
CREATE OR REPLACE VIEW goal_proof_review AS
SELECT g.exploration_id, g.id AS goal_id, r.goal_version, g.content_version AS current_goal_version,
    (g.state='met' AND g.content_version=r.goal_version) AS current,
    r.evidence_id, r.proved_at,
    CASE WHEN access.visible THEN r.evidence_kind END AS kind,
    CASE WHEN NOT r.hide_reason AND goal_review_reason_visible(n.kind,edge.attrs->>'reason',n.payload,f.evidence)
         THEN edge.attrs->>'reason' END AS reason,
    CASE WHEN COALESCE(edge.attrs->>'reason','') <> '' AND
              (r.hide_reason OR NOT goal_review_reason_visible(n.kind,edge.attrs->>'reason',n.payload,f.evidence))
         THEN true ELSE false END AS reason_hidden,
    r.material_version IS NULL AS history_unknown,
    CASE WHEN r.source_exploration_id IS NULL THEN ARRAY['legacy_unattributed']
         WHEN NOT access.visible THEN ARRAY['source_unavailable']
         WHEN n.id IS NULL THEN ARRAY['evidence_removed']
         ELSE array_remove(ARRAY[
             CASE WHEN edge.src_id IS NULL THEN 'relation_removed' END,
             CASE WHEN n.proof_material_version <> r.material_version THEN 'material_changed' END,
             CASE WHEN r.material_version IS NOT NULL AND r.evidence_kind='finding' THEN
                 CASE WHEN f.id IS DISTINCT FROM r.finding_id THEN 'finding_record_changed'
                      WHEN f.evidence_version <> r.finding_version THEN 'finding_evidence_changed' END END,
             CASE WHEN f.id=r.finding_id AND f.status <> r.finding_status THEN 'finding_status_changed' END
         ], NULL) END AS changes,
    array_remove(ARRAY[
        CASE WHEN blackboard_time(n.payload->'evidence_meta'->>'valid_until') <= now() THEN 'expired' END,
        CASE WHEN EXISTS (SELECT 1 FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND
            e.rel='contradicts' AND (e.src_id=n.id OR e.dst_id=n.id)) THEN 'contested' END,
        CASE WHEN EXISTS (SELECT 1 FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND
            e.rel='supersedes' AND e.dst_id=n.id) THEN 'superseded' END
    ], NULL) AS current_flags
FROM goal_proof_refs r
JOIN exploration_nodes g ON g.id=r.goal_id AND g.kind='goal'
CROSS JOIN LATERAL (SELECT COALESCE(r.source_exploration_id=g.exploration_id, false) OR EXISTS (
    SELECT 1 FROM tasks owner JOIN task_relations tr ON tr.task_id=owner.id
    JOIN tasks source ON source.id=tr.source_task_id AND source.deleted_at IS NULL
    WHERE owner.exploration_id=g.exploration_id AND owner.deleted_at IS NULL
        AND source.exploration_id=r.source_exploration_id
) AS visible) access
LEFT JOIN exploration_nodes n ON access.visible AND n.id=r.evidence_id AND n.exploration_id=r.source_exploration_id
LEFT JOIN exploration_edges edge ON edge.exploration_id=g.exploration_id AND edge.src_id=n.id
    AND edge.dst_id=g.id AND edge.rel='proves'
LEFT JOIN LATERAL (SELECT id,evidence_version,status,evidence FROM findings
    WHERE n.kind='finding' AND node_id=n.id AND exploration_id=n.exploration_id
    ORDER BY id DESC LIMIT 1) f ON true;

-- Payload schema stamping for core kinds: raw inserts that bypass the Go store
-- helpers still get schema_version=1 so every reader can rely on the contract.
CREATE OR REPLACE FUNCTION blackboard_payload_schema() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.kind IN ('fact','intent','finding','foothold','credential') THEN
   IF NEW.payload IS NULL THEN NEW.payload='{}'::jsonb; END IF;
   IF NOT (NEW.payload ? 'schema_version') THEN
     NEW.payload=NEW.payload||'{"schema_version":1}'::jsonb;
   ELSIF jsonb_typeof(NEW.payload->'schema_version')<>'number'
      OR (NEW.payload->>'schema_version') <> '1' THEN
     RAISE EXCEPTION 'unsupported node payload.schema_version % (want 1)', NEW.payload->'schema_version' USING ERRCODE='22023';
   END IF;
 END IF;
 RETURN NEW;
END $$;
DO $$ BEGIN
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='trg_blackboard_payload_schema' AND tgrelid='exploration_nodes'::regclass) THEN
   CREATE TRIGGER trg_blackboard_payload_schema BEFORE INSERT OR UPDATE OF payload, kind ON exploration_nodes FOR EACH ROW EXECUTE FUNCTION blackboard_payload_schema();
 END IF;
END $$;

-- Trigram indexes for in-task blackboard search (QueryBlackboard). pg_trgm is
-- optional: on deployments where the extension cannot be installed, search
-- still works through the ILIKE scan, only slower.
DO $$ BEGIN
  BEGIN
    CREATE EXTENSION IF NOT EXISTS pg_trgm;
  EXCEPTION WHEN OTHERS THEN
    RAISE NOTICE 'pg_trgm unavailable, blackboard search indexes skipped: %', SQLERRM;
  END;
  IF EXISTS (SELECT 1 FROM pg_extension WHERE extname='pg_trgm') THEN
    EXECUTE 'CREATE INDEX IF NOT EXISTS idx_expnodes_summary_trgm ON exploration_nodes USING gin ((COALESCE(payload->>''summary'','''')) gin_trgm_ops)';
    EXECUTE 'CREATE INDEX IF NOT EXISTS idx_expnodes_detail_trgm ON exploration_nodes USING gin ((COALESCE(payload->>''detail'','''')) gin_trgm_ops)';
    EXECUTE 'CREATE INDEX IF NOT EXISTS idx_expnodes_hypothesis_trgm ON exploration_nodes USING gin ((COALESCE(payload->>''hypothesis'','''')) gin_trgm_ops)';
  END IF;
END $$;

-- Unified content-addressed artifact store: indexes large spilled tool outputs
-- (Bash, http_request, WebFetch, MCP, run_execution) by SHA-256 so models cite
-- hashes instead of copying megabytes into context.
CREATE TABLE IF NOT EXISTS content_artifacts (
  exploration_id BIGINT NOT NULL,
  sha256         TEXT NOT NULL,
  tool           TEXT NOT NULL DEFAULT '',
  intent_id      BIGINT,
  path           TEXT NOT NULL,
  bytes          BIGINT NOT NULL DEFAULT 0,
  preview        TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (exploration_id, sha256)
);
CREATE INDEX IF NOT EXISTS idx_content_artifacts_exp_created
  ON content_artifacts(exploration_id, created_at DESC);

-- Structured 3-part independent falsification evidence for finding retests
-- (baseline + proof + negative control) and triad_status (complete/partial_warn/not_required).
ALTER TABLE finding_retests ADD COLUMN IF NOT EXISTS baseline_evidence TEXT NOT NULL DEFAULT '';
ALTER TABLE finding_retests ADD COLUMN IF NOT EXISTS proof_evidence TEXT NOT NULL DEFAULT '';
ALTER TABLE finding_retests ADD COLUMN IF NOT EXISTS control_evidence TEXT NOT NULL DEFAULT '';
ALTER TABLE finding_retests ADD COLUMN IF NOT EXISTS triad_status TEXT NOT NULL DEFAULT '';

-- Source evidence version stamps on cross-task experience stores so revocations
-- can be traced cleanly back to the invalidated finding/node version.
ALTER TABLE attack_playbooks ADD COLUMN IF NOT EXISTS source_evidence_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE company_knowledge ADD COLUMN IF NOT EXISTS source_evidence_version BIGINT NOT NULL DEFAULT 0;

-- Partial index for host-computed live intent deduplication (Blackboard 2.0 P0.1).
CREATE INDEX IF NOT EXISTS idx_exploration_nodes_intent_dedup
  ON exploration_nodes(exploration_id, (payload->>'dedup_key'))
  WHERE kind='intent' AND state IN ('open','running','waiting') AND payload ? 'dedup_key';

-- Partial index for unified system hints deduplication (Blackboard 2.0 P0.2).
CREATE INDEX IF NOT EXISTS idx_exploration_nodes_hint_dedup
  ON exploration_nodes(exploration_id, (payload->>'dedup_key'))
  WHERE kind='hint' AND state='active' AND payload ? 'dedup_key';

-- Partial index for ScopedWorkerContext full-history area dead-end lookup
-- (confirmed negative/dead_end facts and ruled_out findings).
CREATE INDEX IF NOT EXISTS idx_expnodes_dead_ends
  ON exploration_nodes(exploration_id, id DESC)
  WHERE (kind='fact' AND state='confirmed' AND (payload->>'polarity'='negative' OR payload->>'fact_type'='dead_end'))
     OR (kind='finding' AND state='ruled_out');

-- Partial/composite indexes for ScopedWorkerContext & AssetFrontier hot paths.
CREATE INDEX IF NOT EXISTS idx_expnodes_techniques
  ON exploration_nodes(exploration_id, id DESC)
  WHERE kind='fact' AND state='confirmed' AND payload->>'fact_type'='technique';

CREATE INDEX IF NOT EXISTS idx_expnodes_shared_peer_facts
  ON exploration_nodes(exploration_id, id DESC)
  WHERE kind='fact' AND state='confirmed' AND payload->'share_with_peers' = 'true'::jsonb;

CREATE INDEX IF NOT EXISTS idx_expanchors_exp_asset
  ON exploration_anchors(exploration_id, asset_id, node_id);

-- Drop 4 strictly redundant prefix indexes covered by wider composite indexes.
DROP INDEX IF EXISTS idx_expnodes_part;
DROP INDEX IF EXISTS idx_expnodes_frontier;
DROP INDEX IF EXISTS idx_expedges_exp_rel;
DROP INDEX IF EXISTS idx_findings_node;
