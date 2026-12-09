-- OpenRouter retired google/gemini-2.5-flash (2026-11-29). Agents that use
-- it, as their model or a fallback, move to google/gemini-3.6-flash, with
-- its list price on OpenRouter on 2026-12-09 and the same tags.
UPDATE ai_agents SET model_id = 'google/gemini-3.6-flash'
WHERE model_provider = 'openrouter' AND model_id = 'google/gemini-2.5-flash';
UPDATE ai_agents
SET fallbacks = ARRAY_REPLACE(fallbacks, 'openrouter/google/gemini-2.5-flash', 'openrouter/google/gemini-3.6-flash')
WHERE 'openrouter/google/gemini-2.5-flash' = ANY(fallbacks);

-- A price an admin already set stays.
INSERT INTO ai_model_prices (
    provider, model_id, input_usd_per_token, output_usd_per_token, cache_read_usd_per_token,
    cache_write_usd_per_token, updated_at
) VALUES (
    'openrouter', 'google/gemini-3.6-flash', 0.00000075, 0.00000375, 0.000000075, 0.0000000416666666666667,
    '2026-12-09T00:00:00Z'
)
ON CONFLICT DO NOTHING;

INSERT INTO ai_model_tags (provider, tag_name, model_id)
SELECT
    provider,
    tag_name,
    'google/gemini-3.6-flash' AS model_id
FROM ai_model_tags
WHERE provider = 'openrouter' AND model_id = 'google/gemini-2.5-flash'
ON CONFLICT DO NOTHING;

DELETE FROM ai_model_tags
WHERE provider = 'openrouter' AND model_id = 'google/gemini-2.5-flash';
DELETE FROM ai_model_prices
WHERE provider = 'openrouter' AND model_id = 'google/gemini-2.5-flash';
