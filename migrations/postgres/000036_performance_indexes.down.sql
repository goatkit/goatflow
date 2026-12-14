-- Reverses 000036_performance_indexes.up.sql.
DROP INDEX IF EXISTS idx_ticket_queue_create;
DROP INDEX IF EXISTS idx_ticket_queue_state;
DROP INDEX IF EXISTS idx_ticket_queue_priority;
DROP INDEX IF EXISTS idx_ticket_customer_create;
DROP INDEX IF EXISTS idx_article_ticket_create;
DROP INDEX IF EXISTS idx_group_user_user_perm;
DROP INDEX IF EXISTS idx_group_role_role_perm;
DROP INDEX IF EXISTS idx_queue_valid_group_name;
