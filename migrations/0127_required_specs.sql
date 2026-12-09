-- A category's specs are suggestions; only required_spec_keys, a few of
-- them, must have a value before a listing goes on sale.
ALTER TABLE categories ADD COLUMN required_spec_keys text[] NOT NULL DEFAULT '{}';
ALTER TABLE categories ADD CONSTRAINT categories_required_specs_check CHECK (required_spec_keys <@ spec_keys) NOT VALID;

UPDATE categories c SET required_spec_keys = v.keys
FROM (VALUES
    ('phones.iphone',      ARRAY['model', 'storage']),
    ('phones.android',     ARRAY['model', 'storage']),
    ('phones.tablet',      ARRAY['model', 'storage']),
    ('phones.watch',       ARRAY['model']),
    ('laptop.macbook',     ARRAY['model']),
    ('laptop.gaming',      ARRAY['cpu', 'gpu']),
    ('laptop.office',      ARRAY['cpu']),
    ('laptop.monitor',     ARRAY['screen_size']),
    ('fashion.men',        ARRAY['size']),
    ('fashion.women',      ARRAY['size']),
    ('fashion.shoes',      ARRAY['size']),
    ('vehicles.motorbike', ARRAY['vehicle_model', 'registration_year']),
    ('vehicles.car',       ARRAY['vehicle_model', 'manufacture_year']),
    ('home.washer',        ARRAY['wash_capacity']),
    ('home.aircon',        ARRAY['power']),
    ('home.bedding',       ARRAY['dimensions']),
    ('baby.clothes',       ARRAY['size']),
    ('sports.clothing',    ARRAY['size']),
    ('camera.body',        ARRAY['model']),
    ('camera.lens',        ARRAY['mount']),
    ('beauty.makeup',      ARRAY['expiry']),
    ('beauty.skincare',    ARRAY['expiry']),
    ('beauty.hair',        ARRAY['expiry']),
    ('beauty.perfume',     ARRAY['volume'])
) AS v (code, keys)
WHERE c.code = v.code;
