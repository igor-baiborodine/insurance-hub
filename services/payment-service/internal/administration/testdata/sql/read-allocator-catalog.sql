-- Identity generation for every Payment ID column and its sequences; Goose's history is excluded.
SELECT format('%s;sequences=%s',
    (SELECT string_agg(table_name || '.' || column_name || '=' || identity_generation, ','
        ORDER BY table_name)
     FROM information_schema.columns
     WHERE table_schema = 'public' AND column_name = 'id' AND is_identity = 'YES'
       AND table_name <> 'goose_db_version'),
    (SELECT string_agg(relname, ',' ORDER BY relname) FROM pg_class
     WHERE relkind = 'S' AND relnamespace = 'public'::regnamespace
       AND oid <> pg_get_serial_sequence('public.goose_db_version', 'id')::regclass))
