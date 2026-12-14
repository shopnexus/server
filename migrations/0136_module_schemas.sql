-- One schema per module. The tables move in the next release; until then
-- every connection also looks in these schemas, so code that names a table
-- without its schema keeps working once it has moved.
CREATE SCHEMA account;
CREATE SCHEMA agent;
CREATE SCHEMA assist;
CREATE SCHEMA boost;
CREATE SCHEMA catalog;
CREATE SCHEMA chat;
CREATE SCHEMA chotot;
CREATE SCHEMA console;
CREATE SCHEMA deal;
CREATE SCHEMA discovery;
CREATE SCHEMA feedback;
CREATE SCHEMA media;
CREATE SCHEMA notification;
CREATE SCHEMA payment;
CREATE SCHEMA platform;
CREATE SCHEMA region;
CREATE SCHEMA shipping;
CREATE SCHEMA support;
CREATE SCHEMA trust;

DO $$
BEGIN
    EXECUTE format(
        'ALTER DATABASE %I SET search_path = "$user", public, account, agent, assist, boost, catalog, chat, chotot, '
        || 'console, deal, discovery, feedback, media, notification, payment, platform, region, shipping, support, trust',
        current_database()
    );
END
$$;
