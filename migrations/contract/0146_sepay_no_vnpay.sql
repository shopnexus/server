-- Once no release that could write vnpay runs, the gateways narrow to
-- SePay and the fake. No stack ever took a VNPay payment.
-- squawk-ignore ban-drop-constraint
ALTER TABLE payment.payments DROP CONSTRAINT payments_gateway_check;
ALTER TABLE payment.payments ADD CONSTRAINT payments_gateway_check
CHECK (gateway IN ('sepay', 'fake')) NOT VALID;
-- Small table: one row per boost purchase.
-- squawk-ignore constraint-missing-not-valid
ALTER TABLE payment.payments VALIDATE CONSTRAINT payments_gateway_check;
