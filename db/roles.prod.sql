\getenv app_password POSTGRES_APP_PASSWORD

SET LOCAL log_min_error_statement = 'panic';

SELECT 'CREATE ROLE hangpt_app LOGIN'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'hangpt_app') \gexec

ALTER ROLE hangpt_app PASSWORD :'app_password';
GRANT USAGE ON SCHEMA public TO hangpt_app;
GRANT SELECT ON users TO hangpt_app;
GRANT SELECT, INSERT, DELETE ON access_rules TO hangpt_app;
GRANT USAGE ON SEQUENCE access_rules_id_seq TO hangpt_app;
