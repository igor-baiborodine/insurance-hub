SELECT EXISTS (
    SELECT 1
    FROM public.policy_document
    WHERE policy_number = $1 AND bytes = $2
)
