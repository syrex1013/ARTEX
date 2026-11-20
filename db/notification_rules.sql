-- Additive: legacy event IDs, snapshots and delivery history remain intact.
ALTER TABLE notification_events ALTER COLUMN finding_id DROP NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_notification_event_rule ON notification_deliveries(event_id,channel_id);

CREATE OR REPLACE FUNCTION notification_event_context() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE task_row RECORD;
BEGIN
 NEW.snapshot := NEW.snapshot || jsonb_build_object('event_id',NEW.id,'kind',NEW.kind,'actor',COALESCE(NULLIF(NEW.snapshot->>'actor',''),'System'));
 IF NEW.snapshot->>'task_id' ~ '^[0-9]+$' THEN
  SELECT t.engagement_id,t.name,e.name AS engagement INTO task_row FROM tasks t JOIN engagements e ON e.id=t.engagement_id WHERE t.id=(NEW.snapshot->>'task_id')::bigint;
  IF FOUND THEN NEW.snapshot := NEW.snapshot || jsonb_build_object('engagement_id',task_row.engagement_id,'engagement',task_row.engagement,'task',task_row.name,'context','engagement'); END IF;
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS notification_event_context ON notification_events;
CREATE TRIGGER notification_event_context BEFORE INSERT ON notification_events FOR EACH ROW EXECUTE FUNCTION notification_event_context();

CREATE OR REPLACE FUNCTION effective_task_status(status text, paused boolean, queued boolean)
RETURNS text LANGUAGE sql IMMUTABLE AS $$
 SELECT CASE WHEN status IN ('done','failed','timeout') THEN status
             WHEN queued THEN 'queued' WHEN paused THEN 'paused' ELSE status END
$$;

CREATE OR REPLACE FUNCTION notify_task_status() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 previous_status TEXT := effective_task_status(OLD.status, OLD.paused, OLD.queued);
 next_status TEXT := effective_task_status(NEW.status, NEW.paused, NEW.queued);
BEGIN
 IF next_status IS DISTINCT FROM previous_status THEN
  INSERT INTO notification_events(kind,snapshot) VALUES('task_status_changed',jsonb_build_object('task_id',NEW.id,'name',NEW.name,'summary',NEW.name,'actor','System','from_status',previous_status,'to_status',next_status));
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS notify_task_status ON tasks;
CREATE TRIGGER notify_task_status AFTER UPDATE OF status,paused,queued ON tasks FOR EACH ROW EXECUTE FUNCTION notify_task_status();

CREATE OR REPLACE FUNCTION notify_approval_request() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE task_row RECORD;
BEGIN
 IF NEW.status='pending' THEN
  SELECT id,engagement_id,name INTO task_row FROM tasks WHERE id::text=NEW.task_id;
  INSERT INTO notification_events(kind,snapshot) VALUES('approval_requested',jsonb_build_object('task_id',COALESCE(task_row.id,0),'name','Approval requested','actor',NEW.agent_name,'summary','Approval requested','to_status','pending'));
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS notify_approval_request ON intercept_pending;
CREATE TRIGGER notify_approval_request AFTER INSERT ON intercept_pending FOR EACH ROW EXECUTE FUNCTION notify_approval_request();

CREATE OR REPLACE FUNCTION notify_shared_chat() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE thread_row RECORD; actor_name TEXT;
BEGIN
 -- Notify human-only threads; private/shared AI conversations never leave the app.
 IF NEW.kind<>'human' OR NEW.attachment_id IS NOT NULL THEN RETURN NEW; END IF;
 SELECT t.id,t.engagement_id,t.title,t.kind,e.name AS engagement INTO thread_row FROM discussion_threads t LEFT JOIN engagements e ON e.id=t.engagement_id WHERE t.id=NEW.thread_id;
 IF thread_row.kind<>'discussion' THEN RETURN NEW; END IF;
 SELECT display_name INTO actor_name FROM local_users WHERE id=NEW.author_id;
 INSERT INTO notification_events(kind,snapshot) VALUES('chat_message',jsonb_build_object('thread_id',NEW.thread_id,'thread',thread_row.title,'name',thread_row.title,'engagement_id',thread_row.engagement_id,'engagement',thread_row.engagement,'context',CASE WHEN thread_row.engagement_id IS NULL THEN 'team' ELSE 'engagement' END,'actor',actor_name,'summary',left(NEW.body,4000)));
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS notify_shared_chat ON discussion_messages;
CREATE TRIGGER notify_shared_chat AFTER INSERT ON discussion_messages FOR EACH ROW EXECUTE FUNCTION notify_shared_chat();
