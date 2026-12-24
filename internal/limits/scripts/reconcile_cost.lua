local RESPONSE_VERSION = 1

local function failure(reason)
  return {RESPONSE_VERSION, -1, reason, 0, 0}
end

local function normalize_decimal(raw)
  if type(raw) ~= "string" or #raw == 0 or #raw > 96
      or string.match(raw, "^%d+%.?%d*$") == nil
      or string.sub(raw, -1) == "." then
    return nil
  end
  local integer, fraction = string.match(raw, "^(%d+)%.?(%d*)$")
  integer = string.gsub(integer, "^0+", "")
  if integer == "" then
    integer = "0"
  end
  fraction = string.gsub(fraction, "0+$", "")
  return fraction == "" and integer or integer .. "." .. fraction
end

local function decimal_parts(raw)
  local normalized = normalize_decimal(raw)
  if normalized == nil then
    return nil
  end
  local integer, fraction = string.match(normalized, "^(%d+)%.?(%d*)$")
  return integer, fraction
end

local function compare_decimal(left, right)
  local left_integer, left_fraction = decimal_parts(left)
  local right_integer, right_fraction = decimal_parts(right)
  if left_integer == nil or right_integer == nil then
    return nil
  end
  if #left_integer ~= #right_integer then
    return #left_integer < #right_integer and -1 or 1
  end
  if left_integer ~= right_integer then
    return left_integer < right_integer and -1 or 1
  end
  local scale = math.max(#left_fraction, #right_fraction)
  left_fraction = left_fraction .. string.rep("0", scale - #left_fraction)
  right_fraction = right_fraction .. string.rep("0", scale - #right_fraction)
  if left_fraction == right_fraction then
    return 0
  end
  return left_fraction < right_fraction and -1 or 1
end

local function read_state(key, expected_fields, current_window)
  local key_type = redis.call("TYPE", key).ok
  if key_type ~= "none" and key_type ~= "hash" then
    return nil
  end
  local values = redis.call("HMGET", key, unpack(expected_fields))
  local present = 0
  for index = 1, #values do
    if values[index] ~= false then
      present = present + 1
    end
  end
  if present == 0 then
    return "missing", "0", 0
  end
  if present ~= #values then
    return nil
  end
  local stored_window = parse_safe_unsigned_integer(values[1])
  local accrued = normalize_decimal(values[2])
  local unpriced = 0
  if #values == 3 then
    unpriced = parse_safe_unsigned_integer(values[3])
  end
  if stored_window == nil or accrued == nil or unpriced == nil or stored_window > current_window then
    return nil
  end
  if stored_window ~= current_window then
    return "stale", "0", 0
  end
  return "current", accrued, unpriced
end


if not ((#KEYS == 5 and #ARGV == 14) or (#KEYS == 6 and #ARGV == 17)) then
  return failure("invalid_arguments")
end

-- Reject stale projections before modifying any balance. No TTL: only a
-- newer committed ledger projection can reduce provisional exposure.
local durable_version, durable_amount
if #KEYS == 6 then
  durable_version = parse_safe_unsigned_integer(ARGV[15])
  durable_amount = normalize_decimal(ARGV[16])
  if durable_version == nil or durable_amount == nil or (ARGV[17]~="0" and ARGV[17]~="1") then return failure("invalid_arguments") end
  local prior = redis.pcall("HMGET",KEYS[6],"version","amount","blocked")
  if prior.err ~= nil then return failure("invalid_arguments") end
  if prior[1] ~= false then
    local version = parse_safe_unsigned_integer(prior[1])
    if version == nil or version > durable_version then return failure("invalid_arguments") end
    if version == durable_version and (prior[2] ~= durable_amount or prior[3] ~= ARGV[17]) then return failure("invalid_arguments") end
  end
end

local snapshot_day = parse_safe_unsigned_integer(ARGV[1])
local daily_accrued = normalize_decimal(ARGV[2])
local snapshot_month = parse_safe_unsigned_integer(ARGV[3])
local monthly_accrued = normalize_decimal(ARGV[4])
local unpriced = parse_safe_unsigned_integer(ARGV[5])
local request_id = ARGV[6]
local snapshot_week = parse_safe_unsigned_integer(ARGV[7])
local weekly_accrued = normalize_decimal(ARGV[8])
if snapshot_day == nil or daily_accrued == nil or snapshot_month == nil
    or monthly_accrued == nil or unpriced == nil
    or snapshot_week == nil or weekly_accrued == nil
    or (request_id ~= "" and not valid_lease(request_id)) then
  return failure("invalid_arguments")
end

local now_ms = current_time()
if now_ms == nil then
  return failure("invalid_server_time")
end

-- Calendar evidence supplies boundaries, not a caller-selected clock. Valkey
-- TIME decides whether each interval is current. Existing current intervals
-- cannot be replaced by an overlapping calendar.
local bounds = {}
local function interval(key, index, snapshot)
  local first = parse_safe_unsigned_integer(ARGV[index])
  local last = parse_safe_unsigned_integer(ARGV[index+1])
  if first == nil or last == nil or first >= last then return nil end
  bounds[key] = {first, last}
  local active = first <= now_ms and now_ms < last
  local existing = redis.pcall("HMGET", key, "starts_at", "ends_at", "window")
  if existing.err == nil and existing[1] ~= false then
    local prior_first = parse_safe_unsigned_integer(existing[1])
    local prior_last = parse_safe_unsigned_integer(existing[2])
    local prior_id = parse_safe_unsigned_integer(existing[3])
    if prior_first ~= nil and prior_last ~= nil and prior_first <= now_ms and now_ms < prior_last
      and (prior_first ~= first or prior_last ~= last or prior_id ~= snapshot) then active = false end
  end
  return snapshot, last - now_ms, active
end
local day_window, day_ttl, day_active = interval(KEYS[1], 9, snapshot_day)
local month_window, month_ttl, month_active = interval(KEYS[2], 11, snapshot_month)
local week_window, week_ttl, week_active = interval(KEYS[5], 13, snapshot_week)
if day_window == nil or month_window == nil or week_window == nil then return failure("invalid_arguments") end
local function record_interval(key)
  redis.call("HSET", key, "starts_at", bounds[key][1], "ends_at", bounds[key][2])
end

local daily_state, current_daily = read_state(KEYS[1], {"window", "accrued"}, day_window)
if daily_state == nil then
  daily_state, current_daily = "malformed", "0"
end
local monthly_state, current_monthly, current_unpriced = read_state(
  KEYS[2], {"window", "accrued", "unpriced"}, month_window
)
if monthly_state == nil then
  monthly_state, current_monthly, current_unpriced = "malformed", "0", 0
end

local reconciled_daily = 0
if day_active then
  if daily_state ~= "current" then
    redis.call("DEL", KEYS[1])
    redis.call("HSET", KEYS[1], "window", day_window, "accrued", daily_accrued)
  elseif compare_decimal(current_daily, daily_accrued) < 0 then
    redis.call("HSET", KEYS[1], "accrued", daily_accrued)
  end
  record_interval(KEYS[1])
  redis.call("PEXPIRE", KEYS[1], day_ttl)
  reconciled_daily = 1
end

local reconciled_monthly = 0
if month_active then
  if monthly_state ~= "current" then
    redis.call("DEL", KEYS[2])
    redis.call(
      "HSET", KEYS[2], "window", month_window, "accrued", monthly_accrued,
      "unpriced", unpriced
    )
  else
    if compare_decimal(current_monthly, monthly_accrued) < 0 then
      redis.call("HSET", KEYS[2], "accrued", monthly_accrued)
    end
    if current_unpriced < unpriced then
      redis.call("HSET", KEYS[2], "unpriced", unpriced)
    end
  end
  record_interval(KEYS[2])
  redis.call("PEXPIRE", KEYS[2], month_ttl)
  reconciled_monthly = 1
end

if week_active then
  local state, accrued = read_state(KEYS[5], {"window", "accrued"}, week_window)
  if state ~= "current" then
    redis.call("DEL", KEYS[5])
    redis.call("HSET", KEYS[5], "window", week_window, "accrued", weekly_accrued)
  elseif compare_decimal(accrued, weekly_accrued) < 0 then
    redis.call("HSET", KEYS[5], "accrued", weekly_accrued)
  end
  record_interval(KEYS[5])
  redis.call("PEXPIRE", KEYS[5], week_ttl)
end

-- The request this snapshot accounts for stops being reserved in the same step
-- that its spend is installed, so the budget never counts it twice, and a replay
-- finds nothing left to remove.
if request_id ~= "" then
  release_lease(KEYS[3], KEYS[4], request_id)
end

if #KEYS == 6 then
  -- Install accrued and lower exposure atomically, never exposing a free gap.
  redis.call("HSET",KEYS[6],"version",ARGV[15],"amount",durable_amount,"blocked",ARGV[17])
  redis.call("PERSIST",KEYS[6])
end
return {RESPONSE_VERSION, 1, "ok", reconciled_daily, reconciled_monthly}
