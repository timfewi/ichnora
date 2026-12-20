-- File-backed roots prefixed with "measured:" require a digest observed
-- during capture. Leave historical roots untouched. The migration ledger
-- prevents older binaries from assigning the wrong meaning to new roots.
UPDATE meta SET value = '3' WHERE key = 'support_root_format';
