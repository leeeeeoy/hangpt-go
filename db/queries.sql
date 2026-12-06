-- name: CheckConnection :one
SELECT 1::integer;

-- name: CreateAdmin :one
INSERT INTO users (username, password_hash, role)
VALUES ($1, $2, 'ADMIN')
ON CONFLICT (username) DO NOTHING
RETURNING id;

-- name: GetLoginUser :one
SELECT id, password_hash FROM users WHERE username = $1;

-- name: GetUserProfile :one
SELECT id, username, role FROM users WHERE id = $1;

-- name: IsAddressBlocked :one
SELECT EXISTS (
    SELECT 1 FROM access_rules
    WHERE sqlc.arg(address)::text::inet <<= network
);

-- name: ListAccessRules :many
SELECT id, network::text AS cidr FROM access_rules ORDER BY id;

-- name: CreateAccessRule :one
INSERT INTO access_rules (network)
VALUES (sqlc.arg(cidr)::text::cidr)
ON CONFLICT (network) DO NOTHING
RETURNING id, network::text AS cidr;

-- name: DeleteAccessRule :one
DELETE FROM access_rules WHERE id = $1 RETURNING id;
