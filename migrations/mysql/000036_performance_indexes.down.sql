-- Reverses 000036_performance_indexes.up.sql.
DROP INDEX IF EXISTS idx_ticket_queue_create ON ticket;
DROP INDEX IF EXISTS idx_ticket_queue_state ON ticket;
DROP INDEX IF EXISTS idx_ticket_queue_priority ON ticket;
DROP INDEX IF EXISTS idx_ticket_customer_create ON ticket;
DROP INDEX IF EXISTS idx_article_ticket_create ON article;
DROP INDEX IF EXISTS idx_group_user_user_perm ON group_user;
DROP INDEX IF EXISTS idx_group_role_role_perm ON group_role;
DROP INDEX IF EXISTS idx_queue_valid_group_name ON queue;
