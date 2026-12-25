alter table twitch_tokens
    add column if not exists needs_reauth boolean not null default false;
