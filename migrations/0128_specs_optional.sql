-- A category's specs are suggestions only: no listing needs any of them, so
-- neither categories nor Chợ Tốt imports keep which ones are missing.
ALTER TABLE categories DROP COLUMN required_spec_keys;
ALTER TABLE chotot_imports DROP COLUMN missing_spec_keys;
