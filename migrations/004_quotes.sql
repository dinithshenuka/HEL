DROP INDEX IF EXISTS hel_tasks_open_creator;
CREATE INDEX hel_tasks_open_creator ON hel_tasks (creator)
    WHERE status IN ('pending', 'assigned', 'quoted', 'funded', 'in_progress');

DROP INDEX IF EXISTS hel_tasks_assignee_open;
CREATE INDEX hel_tasks_assignee_open ON hel_tasks (assignee, created_at DESC, id DESC)
    WHERE status IN ('assigned', 'quoted', 'funded', 'in_progress');
