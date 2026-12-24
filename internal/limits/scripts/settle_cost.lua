-- Settle one request's pending cost reservation: replace its amount with what
-- the request actually cost, or drop it when that is zero. A lease that is not
-- there (already accrued, expired, or never recorded) is left alone and never
-- recreated, which is what keeps a late or repeated settlement from counting
-- spend twice.
-- Response v1: {version, status, detail, settled, 0}
-- status: 1 = ok (settled: 1 when a lease was found), -1 = invalid arguments.
-- KEYS: pending reservations, reservation expiries (same cost owner hash tag).
-- ARGV: lease_id, actual amount ("0" releases), ttl_ms: the most the lease may
--       outlive this call while PostgreSQL prices the request. It only ever
--       shortens the lease granted at admission.

local RESPONSE_VERSION = 1

local function failure(reason)
  return {RESPONSE_VERSION, -1, reason, 0, 0}
end

if #KEYS ~= 2 or #ARGV ~= 3 then
  return failure("invalid_arguments")
end

local lease_id = ARGV[1]
local amount_hi, amount_lo = parse_amount(ARGV[2])
local ttl = parse_safe_unsigned_integer(ARGV[3])
local release = amount_hi ~= nil and amount_hi == 0 and amount_lo == 0
if not valid_lease(lease_id) or amount_hi == nil or ttl == nil or (not release and ttl < 1) then
  return failure("invalid_arguments")
end
local now_ms = current_time()
if now_ms == nil then
  return failure("invalid_server_time")
end

local sum_hi, sum_lo = pending_total(KEYS[1], KEYS[2], now_ms)
local held = redis.call("HGET", KEYS[1], lease_id)
if held == false then
  return {RESPONSE_VERSION, 1, "ok", 0, 0}
end
-- A lease past its expiry no longer counts, so settling must not revive it even
-- when the sweep above stopped before reaching it.
local expiry = redis.call("ZSCORE", KEYS[2], lease_id)
if expiry ~= false and tonumber(expiry) <= now_ms then
  remove_lease(KEYS[1], KEYS[2], lease_id, held, sum_hi, sum_lo)
  return {RESPONSE_VERSION, 1, "ok", 0, 0}
end
if release then
  remove_lease(KEYS[1], KEYS[2], lease_id, held, sum_hi, sum_lo)
else
  local held_hi, held_lo = parse_amount(held)
  if held_hi ~= nil then
    sum_hi, sum_lo = sub_amount(sum_hi, sum_lo, held_hi, held_lo)
  end
  sum_hi, sum_lo = add_amount(sum_hi, sum_lo, amount_hi, amount_lo)
  store_lease(KEYS[1], KEYS[2], lease_id, amount_hi, amount_lo, sum_hi, sum_lo, now_ms + ttl, true)
end
return {RESPONSE_VERSION, 1, "ok", 1, 0}
