-- Once no process of the release before runs: the compat views and the wide
-- search_path go, and so do the tables, columns and indexes no code uses.
-- squawk-ignore-file ban-drop-column, ban-drop-table, ban-drop-index
-- squawk-ignore-file require-concurrent-index-deletion, constraint-missing-not-valid

DROP VIEW public.account_blocks;
DROP VIEW public.account_follows;
DROP VIEW public.agent_approvals;
DROP VIEW public.agent_connectors;
DROP VIEW public.agent_conversation_hosts;
DROP VIEW public.agent_conversation_secrets;
DROP VIEW public.agent_conversation_skills;
DROP VIEW public.agent_egress_asks;
DROP VIEW public.agent_files;
DROP VIEW public.agent_guardrails;
DROP VIEW public.agent_hidden_values;
DROP VIEW public.agent_memory_notes;
DROP VIEW public.agent_plugin_bundles;
DROP VIEW public.agent_plugin_marketplaces;
DROP VIEW public.agent_plugin_reviews;
DROP VIEW public.agent_plugin_secrets;
DROP VIEW public.agent_plugins;
DROP VIEW public.agent_rate_limits;
DROP VIEW public.agent_skill_bundles;
DROP VIEW public.agent_skill_uploads;
DROP VIEW public.agent_skills;
DROP VIEW public.agent_turn_calls;
DROP VIEW public.agent_turn_events;
DROP VIEW public.agent_turns;
DROP VIEW public.agent_workspaces;
DROP VIEW public.chotot_codes;
DROP VIEW public.chotot_imports;
DROP VIEW public.chotot_links;
DROP VIEW public.console_dashboard_sessions;
DROP VIEW public.console_dashboard_tickets;
DROP VIEW public.console_dashboards;
DROP VIEW public.console_login_locks;
DROP VIEW public.console_members;
DROP VIEW public.console_sessions;
DROP VIEW public.deal_moves;
DROP VIEW public.notification_settings;
DROP VIEW public.shipping_settings;

DO $$
BEGIN
    EXECUTE format('ALTER DATABASE %I RESET search_path', current_database());
END
$$;

DROP TABLE agent.legacy_agent_document_versions, agent.legacy_agent_documents, agent.legacy_agent_skills,
agent.legacy_agent_tool_calls, agent.legacy_agent_turn_events, agent.legacy_agent_turn_inputs, agent.legacy_agent_turns;

ALTER TABLE catalog.categories DROP COLUMN spec_labels;
ALTER TABLE assist.listing_reads DROP COLUMN link_site,
DROP COLUMN link_list_id,
DROP COLUMN link_url,
DROP COLUMN link_photos,
DROP COLUMN contact_removed;
ALTER TABLE account.credentials DROP COLUMN updated_at;
ALTER TABLE account.otp_challenges DROP COLUMN ip;
ALTER TABLE account.identities DROP COLUMN last_used_at;
ALTER TABLE support.tickets DROP COLUMN resolved_by;
ALTER TABLE notification.notifications DROP COLUMN created_at;
ALTER TABLE notification.push_tokens DROP COLUMN updated_at;
ALTER TABLE trust.scam_warnings DROP COLUMN suspect_id, DROP COLUMN updated_at;
ALTER TABLE trust.review_helpful DROP COLUMN created_at;
ALTER TABLE agent.agent_conversations DROP COLUMN updated_at;
ALTER TABLE agent.turn_calls DROP COLUMN method, DROP COLUMN path;
ALTER TABLE agent.rate_limits DROP COLUMN member_id;
ALTER TABLE agent.workspaces DROP COLUMN bytes;
ALTER TABLE agent.skill_bundles DROP COLUMN size_bytes;
ALTER TABLE agent.plugin_bundles DROP COLUMN size_bytes;
ALTER TABLE agent.skill_uploads DROP COLUMN uploaded_by;
ALTER TABLE agent.plugin_reviews DROP COLUMN created_by;
ALTER TABLE console.login_locks DROP COLUMN updated_at;
ALTER TABLE shipping.shipment_events DROP COLUMN received_at;
ALTER TABLE catalog.listing_text_vectors DROP COLUMN embedded_at;
ALTER TABLE catalog.listing_photo_vectors DROP COLUMN embedded_at;
ALTER TABLE discovery.search_text_vectors DROP COLUMN created_at;

-- listing_reads keeps a day of rows, so the check scans next to nothing.
ALTER TABLE assist.listing_reads DROP CONSTRAINT listing_reads_source_check,
ADD CONSTRAINT listing_reads_source_check CHECK (source IN ('video', 'photo'));

DROP INDEX boost.boosts_seller;
DROP INDEX catalog.listings_price_sample;
