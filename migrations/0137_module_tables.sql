-- Every table moves to its module's schema, and the module prefix goes where
-- it repeats the schema. Code of the release before names tables without a
-- schema: it finds a moved table through search_path (0136) and a renamed
-- one through a view under its old name, which the contract drops.
-- The moves and renames are safe here for that reason.
-- squawk-ignore-file ban-set-schema, renaming-table, ban-drop-not-null

ALTER TABLE public.account_blocks SET SCHEMA account;
ALTER TABLE public.account_follows SET SCHEMA account;
ALTER TABLE public.accounts SET SCHEMA account;
ALTER TABLE public.addresses SET SCHEMA account;
ALTER TABLE public.credentials SET SCHEMA account;
ALTER TABLE public.identities SET SCHEMA account;
ALTER TABLE public.otp_challenges SET SCHEMA account;
ALTER TABLE public.otp_quotas SET SCHEMA account;
ALTER TABLE public.sessions SET SCHEMA account;
ALTER TABLE public.agent_approvals SET SCHEMA agent;
ALTER TABLE public.agent_connectors SET SCHEMA agent;
ALTER TABLE public.agent_conversation_hosts SET SCHEMA agent;
ALTER TABLE public.agent_conversation_secrets SET SCHEMA agent;
ALTER TABLE public.agent_conversation_skills SET SCHEMA agent;
ALTER TABLE public.agent_conversations SET SCHEMA agent;
ALTER TABLE public.agent_egress_asks SET SCHEMA agent;
ALTER TABLE public.agent_files SET SCHEMA agent;
ALTER TABLE public.agent_guardrails SET SCHEMA agent;
ALTER TABLE public.agent_hidden_values SET SCHEMA agent;
ALTER TABLE public.agent_memory_notes SET SCHEMA agent;
ALTER TABLE public.agent_messages SET SCHEMA agent;
ALTER TABLE public.agent_plugin_bundles SET SCHEMA agent;
ALTER TABLE public.agent_plugin_marketplaces SET SCHEMA agent;
ALTER TABLE public.agent_plugin_reviews SET SCHEMA agent;
ALTER TABLE public.agent_plugin_secrets SET SCHEMA agent;
ALTER TABLE public.agent_plugins SET SCHEMA agent;
ALTER TABLE public.agent_rate_limits SET SCHEMA agent;
ALTER TABLE public.agent_skill_bundles SET SCHEMA agent;
ALTER TABLE public.agent_skill_uploads SET SCHEMA agent;
ALTER TABLE public.agent_skills SET SCHEMA agent;
ALTER TABLE public.agent_turn_calls SET SCHEMA agent;
ALTER TABLE public.agent_turn_events SET SCHEMA agent;
ALTER TABLE public.agent_turns SET SCHEMA agent;
ALTER TABLE public.agent_workspaces SET SCHEMA agent;
ALTER TABLE public.ai_agent_callers SET SCHEMA agent;
ALTER TABLE public.ai_agent_connectors SET SCHEMA agent;
ALTER TABLE public.ai_agent_plugins SET SCHEMA agent;
ALTER TABLE public.ai_agent_skills SET SCHEMA agent;
ALTER TABLE public.ai_agent_versions SET SCHEMA agent;
ALTER TABLE public.ai_agents SET SCHEMA agent;
ALTER TABLE public.ai_model_prices SET SCHEMA agent;
ALTER TABLE public.ai_model_tags SET SCHEMA agent;
ALTER TABLE public.ai_tags SET SCHEMA agent;
ALTER TABLE public.console_agent_reads SET SCHEMA agent;
ALTER TABLE public.legacy_agent_document_versions SET SCHEMA agent;
ALTER TABLE public.legacy_agent_documents SET SCHEMA agent;
ALTER TABLE public.legacy_agent_skills SET SCHEMA agent;
ALTER TABLE public.legacy_agent_tool_calls SET SCHEMA agent;
ALTER TABLE public.legacy_agent_turn_events SET SCHEMA agent;
ALTER TABLE public.legacy_agent_turn_inputs SET SCHEMA agent;
ALTER TABLE public.legacy_agent_turns SET SCHEMA agent;
ALTER TABLE public.listing_read_transcripts SET SCHEMA assist;
ALTER TABLE public.listing_reads SET SCHEMA assist;
ALTER TABLE public.boosts SET SCHEMA boost;
ALTER TABLE public.categories SET SCHEMA catalog;
ALTER TABLE public.category_names SET SCHEMA catalog;
ALTER TABLE public.listing_drafts SET SCHEMA catalog;
ALTER TABLE public.listing_photo_vectors SET SCHEMA catalog;
ALTER TABLE public.listing_text_vectors SET SCHEMA catalog;
ALTER TABLE public.listings SET SCHEMA catalog;
ALTER TABLE public.spec_names SET SCHEMA catalog;
ALTER TABLE public.specs SET SCHEMA catalog;
ALTER TABLE public.conversation_members SET SCHEMA chat;
ALTER TABLE public.conversations SET SCHEMA chat;
ALTER TABLE public.messages SET SCHEMA chat;
ALTER TABLE public.quick_replies SET SCHEMA chat;
ALTER TABLE public.reply_samples SET SCHEMA chat;
ALTER TABLE public.chotot_codes SET SCHEMA chotot;
ALTER TABLE public.chotot_imports SET SCHEMA chotot;
ALTER TABLE public.chotot_links SET SCHEMA chotot;
ALTER TABLE public.console_dashboard_sessions SET SCHEMA console;
ALTER TABLE public.console_dashboard_tickets SET SCHEMA console;
ALTER TABLE public.console_dashboards SET SCHEMA console;
ALTER TABLE public.console_login_locks SET SCHEMA console;
ALTER TABLE public.console_members SET SCHEMA console;
ALTER TABLE public.console_sessions SET SCHEMA console;
ALTER TABLE public.deal_moves SET SCHEMA deal;
ALTER TABLE public.deals SET SCHEMA deal;
ALTER TABLE public.orders SET SCHEMA deal;
ALTER TABLE public.hidden_listings SET SCHEMA discovery;
ALTER TABLE public.listing_arrivals SET SCHEMA discovery;
ALTER TABLE public.listing_view_days SET SCHEMA discovery;
ALTER TABLE public.listing_view_marks SET SCHEMA discovery;
ALTER TABLE public.saved_listings SET SCHEMA discovery;
ALTER TABLE public.search_history SET SCHEMA discovery;
ALTER TABLE public.search_model_uses SET SCHEMA discovery;
ALTER TABLE public.search_photo_vectors SET SCHEMA discovery;
ALTER TABLE public.search_text_vectors SET SCHEMA discovery;
ALTER TABLE public.search_understandings SET SCHEMA discovery;
ALTER TABLE public.search_watches SET SCHEMA discovery;
ALTER TABLE public.feedback SET SCHEMA feedback;
ALTER TABLE public.uploads SET SCHEMA media;
ALTER TABLE public.notification_settings SET SCHEMA notification;
ALTER TABLE public.notifications SET SCHEMA notification;
ALTER TABLE public.push_tokens SET SCHEMA notification;
ALTER TABLE public.payments SET SCHEMA payment;
ALTER TABLE public.account_update_seqs SET SCHEMA platform;
ALTER TABLE public.account_updates SET SCHEMA platform;
ALTER TABLE public.console_actions SET SCHEMA platform;
ALTER TABLE public.events SET SCHEMA platform;
ALTER TABLE public.server_processes SET SCHEMA platform;
ALTER TABLE public.communes SET SCHEMA region;
ALTER TABLE public.provinces SET SCHEMA region;
ALTER TABLE public.carrier_accounts SET SCHEMA shipping;
ALTER TABLE public.shipment_events SET SCHEMA shipping;
ALTER TABLE public.shipping_settings SET SCHEMA shipping;
ALTER TABLE public.ticket_events SET SCHEMA support;
ALTER TABLE public.ticket_message_receipts SET SCHEMA support;
ALTER TABLE public.ticket_replies SET SCHEMA support;
ALTER TABLE public.tickets SET SCHEMA support;
ALTER TABLE public.report_resolutions SET SCHEMA trust;
ALTER TABLE public.reports SET SCHEMA trust;
ALTER TABLE public.review_helpful SET SCHEMA trust;
ALTER TABLE public.reviews SET SCHEMA trust;
ALTER TABLE public.scam_checks SET SCHEMA trust;
ALTER TABLE public.scam_warnings SET SCHEMA trust;
ALTER SEQUENCE public.order_codes SET SCHEMA deal;
ALTER FUNCTION public.listing_code(uuid, int) SET SCHEMA catalog;

ALTER TABLE account.account_blocks RENAME TO blocks;
ALTER TABLE account.account_follows RENAME TO follows;
ALTER TABLE agent.agent_approvals RENAME TO approvals;
ALTER TABLE agent.agent_connectors RENAME TO connectors;
ALTER TABLE agent.agent_conversation_hosts RENAME TO conversation_hosts;
ALTER TABLE agent.agent_conversation_secrets RENAME TO conversation_secrets;
ALTER TABLE agent.agent_conversation_skills RENAME TO conversation_skills;
ALTER TABLE agent.agent_egress_asks RENAME TO egress_asks;
ALTER TABLE agent.agent_files RENAME TO files;
ALTER TABLE agent.agent_guardrails RENAME TO guardrails;
ALTER TABLE agent.agent_hidden_values RENAME TO hidden_values;
ALTER TABLE agent.agent_memory_notes RENAME TO memory_notes;
ALTER TABLE agent.agent_plugin_bundles RENAME TO plugin_bundles;
ALTER TABLE agent.agent_plugin_marketplaces RENAME TO plugin_marketplaces;
ALTER TABLE agent.agent_plugin_reviews RENAME TO plugin_reviews;
ALTER TABLE agent.agent_plugin_secrets RENAME TO plugin_secrets;
ALTER TABLE agent.agent_plugins RENAME TO plugins;
ALTER TABLE agent.agent_rate_limits RENAME TO rate_limits;
ALTER TABLE agent.agent_skill_bundles RENAME TO skill_bundles;
ALTER TABLE agent.agent_skill_uploads RENAME TO skill_uploads;
ALTER TABLE agent.agent_skills RENAME TO skills;
ALTER TABLE agent.agent_turn_calls RENAME TO turn_calls;
ALTER TABLE agent.agent_turn_events RENAME TO turn_events;
ALTER TABLE agent.agent_turns RENAME TO turns;
ALTER TABLE agent.agent_workspaces RENAME TO workspaces;
ALTER TABLE chotot.chotot_codes RENAME TO codes;
ALTER TABLE chotot.chotot_imports RENAME TO imports;
ALTER TABLE chotot.chotot_links RENAME TO links;
ALTER TABLE console.console_dashboard_sessions RENAME TO dashboard_sessions;
ALTER TABLE console.console_dashboard_tickets RENAME TO dashboard_tickets;
ALTER TABLE console.console_dashboards RENAME TO dashboards;
ALTER TABLE console.console_login_locks RENAME TO login_locks;
ALTER TABLE console.console_members RENAME TO members;
ALTER TABLE console.console_sessions RENAME TO sessions;
ALTER TABLE deal.deal_moves RENAME TO moves;
ALTER TABLE notification.notification_settings RENAME TO settings;
ALTER TABLE shipping.shipping_settings RENAME TO settings;

-- A compat view keeps every column of its table.
-- noqa: disable=AM04
CREATE VIEW public.account_blocks AS SELECT * FROM account.blocks;
CREATE VIEW public.account_follows AS SELECT * FROM account.follows;
CREATE VIEW public.agent_approvals AS SELECT * FROM agent.approvals;
CREATE VIEW public.agent_connectors AS SELECT * FROM agent.connectors;
CREATE VIEW public.agent_conversation_hosts AS SELECT * FROM agent.conversation_hosts;
CREATE VIEW public.agent_conversation_secrets AS SELECT * FROM agent.conversation_secrets;
CREATE VIEW public.agent_conversation_skills AS SELECT * FROM agent.conversation_skills;
CREATE VIEW public.agent_egress_asks AS SELECT * FROM agent.egress_asks;
CREATE VIEW public.agent_files AS SELECT * FROM agent.files;
CREATE VIEW public.agent_guardrails AS SELECT * FROM agent.guardrails;
CREATE VIEW public.agent_hidden_values AS SELECT * FROM agent.hidden_values;
CREATE VIEW public.agent_memory_notes AS SELECT * FROM agent.memory_notes;
CREATE VIEW public.agent_plugin_bundles AS SELECT * FROM agent.plugin_bundles;
CREATE VIEW public.agent_plugin_marketplaces AS SELECT * FROM agent.plugin_marketplaces;
CREATE VIEW public.agent_plugin_reviews AS SELECT * FROM agent.plugin_reviews;
CREATE VIEW public.agent_plugin_secrets AS SELECT * FROM agent.plugin_secrets;
CREATE VIEW public.agent_plugins AS SELECT * FROM agent.plugins;
CREATE VIEW public.agent_rate_limits AS SELECT * FROM agent.rate_limits;
CREATE VIEW public.agent_skill_bundles AS SELECT * FROM agent.skill_bundles;
CREATE VIEW public.agent_skill_uploads AS SELECT * FROM agent.skill_uploads;
CREATE VIEW public.agent_skills AS SELECT * FROM agent.skills;
CREATE VIEW public.agent_turn_calls AS SELECT * FROM agent.turn_calls;
CREATE VIEW public.agent_turn_events AS SELECT * FROM agent.turn_events;
CREATE VIEW public.agent_turns AS SELECT * FROM agent.turns;
CREATE VIEW public.agent_workspaces AS SELECT * FROM agent.workspaces;
CREATE VIEW public.chotot_codes AS SELECT * FROM chotot.codes;
CREATE VIEW public.chotot_imports AS SELECT * FROM chotot.imports;
CREATE VIEW public.chotot_links AS SELECT * FROM chotot.links;
CREATE VIEW public.console_dashboard_sessions AS SELECT * FROM console.dashboard_sessions;
CREATE VIEW public.console_dashboard_tickets AS SELECT * FROM console.dashboard_tickets;
CREATE VIEW public.console_dashboards AS SELECT * FROM console.dashboards;
CREATE VIEW public.console_login_locks AS SELECT * FROM console.login_locks;
CREATE VIEW public.console_members AS SELECT * FROM console.members;
CREATE VIEW public.console_sessions AS SELECT * FROM console.sessions;
CREATE VIEW public.deal_moves AS SELECT * FROM deal.moves;
CREATE VIEW public.notification_settings AS SELECT * FROM notification.settings;
CREATE VIEW public.shipping_settings AS SELECT * FROM shipping.settings;
-- noqa: enable=AM04

-- What one module reads of another's tables, as views the owner keeps.
CREATE VIEW account.public_accounts AS SELECT
    id,
    status,
    display_name
FROM account.accounts;
CREATE VIEW account.block_pairs AS SELECT
    blocker_id,
    blocked_id
FROM account.blocks;
CREATE VIEW account.address_owners AS SELECT
    id,
    account_id
FROM account.addresses;
CREATE VIEW catalog.listing_refs AS SELECT
    id,
    seller_id,
    title,
    status
FROM catalog.listings;
CREATE VIEW deal.deal_parties AS SELECT
    id,
    conversation_id,
    buyer_id,
    seller_id
FROM deal.deals;
CREATE VIEW chat.message_refs AS SELECT
    id,
    conversation_id,
    sender_id,
    created_at,
    status
FROM chat.messages;
CREATE VIEW console.member_names AS SELECT
    id,
    display_name
FROM console.members;
CREATE VIEW shipping.carrier_shops AS SELECT
    account_id,
    carrier,
    shop_code
FROM shipping.carrier_accounts;

-- Columns the contract drops: the code stops writing them now.
-- squawk-ignore-file ban-drop-not-null
ALTER TABLE agent.agent_conversations ALTER COLUMN updated_at SET DEFAULT now();
ALTER TABLE agent.plugin_bundles ALTER COLUMN size_bytes SET DEFAULT 0;
ALTER TABLE agent.skill_bundles ALTER COLUMN size_bytes SET DEFAULT 0;
ALTER TABLE agent.turn_calls ALTER COLUMN method SET DEFAULT '';
ALTER TABLE agent.turn_calls ALTER COLUMN path SET DEFAULT '';
ALTER TABLE agent.workspaces ALTER COLUMN bytes SET DEFAULT 0;
ALTER TABLE catalog.listing_photo_vectors ALTER COLUMN embedded_at SET DEFAULT now();
ALTER TABLE catalog.listing_text_vectors ALTER COLUMN embedded_at SET DEFAULT now();
ALTER TABLE console.login_locks ALTER COLUMN updated_at SET DEFAULT now();
ALTER TABLE discovery.search_text_vectors ALTER COLUMN created_at SET DEFAULT now();
ALTER TABLE notification.notifications ALTER COLUMN created_at SET DEFAULT now();
ALTER TABLE notification.push_tokens ALTER COLUMN updated_at SET DEFAULT now();
ALTER TABLE shipping.shipment_events ALTER COLUMN received_at SET DEFAULT now();
ALTER TABLE trust.review_helpful ALTER COLUMN created_at SET DEFAULT now();
ALTER TABLE trust.scam_warnings ALTER COLUMN updated_at SET DEFAULT now();
ALTER TABLE agent.skill_uploads ALTER COLUMN uploaded_by DROP NOT NULL;
ALTER TABLE agent.plugin_reviews ALTER COLUMN created_by DROP NOT NULL;
ALTER TABLE agent.rate_limits ALTER COLUMN member_id DROP NOT NULL;
ALTER TABLE trust.scam_warnings ALTER COLUMN suspect_id DROP NOT NULL;
ALTER TABLE account.otp_challenges ALTER COLUMN ip DROP NOT NULL;
