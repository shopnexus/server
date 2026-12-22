-- Payments go through SePay's payment gateway instead of VNPay. The
-- gateways widen, so the release before still writes only ones it knows.
-- squawk-ignore ban-drop-constraint
ALTER TABLE payment.payments DROP CONSTRAINT payments_gateway_check;
ALTER TABLE payment.payments ADD CONSTRAINT payments_gateway_check CHECK (gateway IN ('vnpay', 'sepay', 'fake')) NOT VALID;
-- Small table: one row per boost purchase.
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE payment.payments VALIDATE CONSTRAINT payments_gateway_check;
