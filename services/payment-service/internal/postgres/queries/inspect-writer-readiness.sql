-- $1 is the writer role. Bounded reads prove the session identity and access to every table the
-- service requires; a missing table or privilege fails the query.
SELECT current_user = $1 AND session_user = $1 AND current_database() = 'payment'
    AND (SELECT count(*) FROM (SELECT 1 FROM public.policy_account LIMIT 1) AS t) >= 0
    AND (SELECT count(*) FROM (SELECT 1 FROM public.accounting_entry LIMIT 1) AS t) >= 0
    AND (SELECT count(*) FROM (SELECT 1 FROM public.statement_receipt LIMIT 1) AS t) >= 0
