-- Once no release that could write vnpay runs, the gateways narrow to
-- SePay and the fake. No stack ever took a VNPay payment.
-- squawk-ignore ban-drop-constraint
ALTER TABLE payment.payments DROP CONSTRAINT payments_gateway_check;
ALTER TABLE payment.payments ADD CONSTRAINT payments_gateway_check CHECK (gateway IN ('sepay', 'fake'));
