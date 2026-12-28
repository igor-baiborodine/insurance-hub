-- +goose Up
CREATE TABLE public.product (
    code varchar(255) PRIMARY KEY,
    definition jsonb NOT NULL
);
