local RESPONSE_VERSION = 1
local PENDING_RETRY_MS = 1000

local function failure(reason)
  return {RESPONSE_VERSION, -1, reason, 0, 0, 0}
end

local function read_state(key, expected_fields, now_ms, calendar)
  local count = #expected_fields
  expected_fields[count+1] = "starts_at"
  expected_fields[count+2] = "ends_at"
  local values = redis.pcall("HMGET", key, unpack(expected_fields))
  -- A key of another type answers with an error, not an array.
  if values.err ~= nil then
    return nil, 0, 0, 0, 0
  end
  local present = 0
  for index = 1, count + 2 do
    if values[index] ~= false then
      present = present + 1
    end
  end
  if present == 0 then
    return "missing", 0, 0, 0, 0
  end
  if present ~= count + 2 then
    return nil, 0, 0, 0, 0
  end
  local stored_window = parse_safe_unsigned_integer(values[1])
  local accrued_hi, accrued_lo = parse_amount(values[2])
  local first = parse_safe_unsigned_integer(values[count+1])
  local last = parse_safe_unsigned_integer(values[count+2])
  if stored_window == nil or accrued_hi == nil or first == nil or last == nil or first >= last then
    return nil, 0, 0, 0, 0
  end
  if count == 3 and parse_safe_unsigned_integer(values[3]) == nil then
    return nil, 0, 0, 0, 0
  end
  -- A prior policy can still have a live calendar. Fail closed until a full
  -- ledger rebuild installs the duration or lifetime end expected by this call.
  if calendar and calendar ~= tostring(last - first) and calendar ~= "until:" .. tostring(last) then
    return "stale", 0, 0, 0, stored_window
  end
  if now_ms < first or now_ms >= last then
    return "stale", 0, 0, 0, stored_window, 0, 0
  end
  local credit_hi, credit_lo = 0, 0
  local raw_credit = redis.pcall("HGET", key, "rollover_credit")
  if raw_credit ~= false then
    if type(raw_credit) ~= "string" then
      return nil, 0, 0, 0, 0, 0, 0
    end
    credit_hi, credit_lo = parse_amount(raw_credit)
    if credit_hi == nil then
      return nil, 0, 0, 0, 0, 0, 0
    end
  end
  return "current", accrued_hi, accrued_lo, last - now_ms, stored_window, credit_hi, credit_lo
end

-- KEYS: day balance, month balance, pending reservations, reservation expiries, week balance,
--       durable exposure, optional total balance (all carry the cost owner's Valkey Cluster hash tag).
-- ARGV: daily_limit, monthly_limit, amount, lease_id, lease_ttl_ms, weekly_limit,
--       increases, optional total_limit and calendar (duration ms or until:end_ms).
--       An empty limit disables that window. An amount of 0 is a request nothing could price, which is judged on accrued spend
--       alone and leaves nothing pending. "check" reads availability including
--       pending spend without modifying any key. "verify" is "check" for a debit
--       whose own bound the durable exposure already holds, so it may reach a
--       limit exactly. A debit with a zero bound holds nothing and is sent as 0.
if not ((#KEYS == 6 and #ARGV == 7) or (#KEYS == 7 and #ARGV == 9)) then
  return failure("invalid_arguments")
end

-- A limit is positive and below 10^12, which is as large as the API accepts: past
-- that, an amount could not be told from one that saturates.
local function parse_limit(raw)
  local hi, lo = parse_amount(raw)
  if hi == nil or hi >= UNIT or (hi == 0 and lo == 0) then
    return nil
  end
  return hi, lo
end

local weekly_limit = ARGV[6]
local total_limit = #ARGV == 9 and ARGV[8] or ""
local daily_hi, daily_lo, monthly_hi, monthly_lo, weekly_hi, weekly_lo, total_hi, total_lo
if ARGV[1] ~= "" then
  daily_hi, daily_lo = parse_limit(ARGV[1])
end
if ARGV[2] ~= "" then
  monthly_hi, monthly_lo = parse_limit(ARGV[2])
end
if weekly_limit ~= "" then weekly_hi, weekly_lo = parse_limit(weekly_limit) end
if total_limit ~= "" then total_hi, total_lo = parse_limit(total_limit) end
local verify = ARGV[3] == "verify"
local read_only = ARGV[3] == "check" or verify
local amount_hi, amount_lo = 0, 0
if not read_only then
  amount_hi, amount_lo = parse_amount(ARGV[3])
end
local lease_ttl = parse_safe_unsigned_integer(ARGV[5])
local priced = amount_hi ~= nil and (amount_hi > 0 or amount_lo > 0)
if amount_hi == nil or lease_ttl == nil
    or (priced and (lease_ttl < 1 or not valid_lease(ARGV[4])))
    or (ARGV[1] ~= "" and daily_hi == nil)
    or (ARGV[2] ~= "" and monthly_hi == nil)
    or (weekly_limit ~= "" and weekly_hi == nil)
    or (total_limit ~= "" and total_hi == nil) then
  return failure("invalid_arguments")
end

local now_ms = current_time()
if now_ms == nil then
  return failure("invalid_server_time")
end
local day_window, month_window, week_window, total_window = 0, 0, 0, 0
local day_ttl, month_ttl, week_ttl, total_ttl = 0, 0, 0, 0

local daily_state, daily_spent_hi, daily_spent_lo = "disabled", 0, 0
local daily_credit_hi, daily_credit_lo = 0, 0
if daily_hi ~= nil then
  daily_state, daily_spent_hi, daily_spent_lo, day_ttl, day_window, daily_credit_hi, daily_credit_lo = read_state(KEYS[1], {"window", "accrued"}, now_ms)
  if daily_state == nil then
    return {RESPONSE_VERSION, -1, "malformed_daily_cost_state", 0, day_window, month_window}
  end
  if daily_state == "current" and (daily_credit_hi > 0 or daily_credit_lo > 0) then
    daily_hi, daily_lo = add_amount(daily_hi, daily_lo, daily_credit_hi, daily_credit_lo)
  end
end
local monthly_state, monthly_spent_hi, monthly_spent_lo = "disabled", 0, 0
local monthly_credit_hi, monthly_credit_lo = 0, 0
if monthly_hi ~= nil then
  monthly_state, monthly_spent_hi, monthly_spent_lo, month_ttl, month_window, monthly_credit_hi, monthly_credit_lo = read_state(
    KEYS[2], {"window", "accrued", "unpriced"}, now_ms
  )
  if monthly_state == nil then
    return {RESPONSE_VERSION, -1, "malformed_monthly_cost_state", 0, day_window, month_window}
  end
  if monthly_state == "current" and (monthly_credit_hi > 0 or monthly_credit_lo > 0) then
    monthly_hi, monthly_lo = add_amount(monthly_hi, monthly_lo, monthly_credit_hi, monthly_credit_lo)
  end
end

local weekly_state, weekly_spent_hi, weekly_spent_lo = "disabled", 0, 0
local weekly_credit_hi, weekly_credit_lo = 0, 0
if weekly_hi ~= nil then
  weekly_state, weekly_spent_hi, weekly_spent_lo, week_ttl, week_window, weekly_credit_hi, weekly_credit_lo = read_state(
    KEYS[5], {"window", "accrued"}, now_ms
  )
  if weekly_state == nil then
    return {RESPONSE_VERSION, -1, "malformed_weekly_cost_state", 0, day_window, month_window}
  end
  if weekly_state == "current" and (weekly_credit_hi > 0 or weekly_credit_lo > 0) then
    weekly_hi, weekly_lo = add_amount(weekly_hi, weekly_lo, weekly_credit_hi, weekly_credit_lo)
  end
end

local total_state, total_spent_hi, total_spent_lo = "disabled", 0, 0
local total_credit_hi, total_credit_lo = 0, 0
local total_lifetime = total_hi ~= nil and string.sub(ARGV[9], 1, 6) == "until:"
if total_hi ~= nil then
  total_state, total_spent_hi, total_spent_lo, total_ttl, total_window, total_credit_hi, total_credit_lo = read_state(
    KEYS[7], {"window", "accrued"}, now_ms, ARGV[9]
  )
  if total_state == nil then
    return {RESPONSE_VERSION, -1, "malformed_total_cost_state", 0, day_window, month_window}
  end
  if total_state == "current" and (total_credit_hi > 0 or total_credit_lo > 0) then
    total_hi, total_lo = add_amount(total_hi, total_lo, total_credit_hi, total_credit_lo)
  end
end

-- Optional grants are immutable authority evidence, not caller input. They
-- add to an existing cap only during their original period and server-time span.
if ARGV[7] ~= "" then
  local ok, grants = pcall(cjson.decode, ARGV[7])
  if not ok or type(grants) ~= "table" or #grants > 24 then return failure("invalid_arguments") end
  for _, grant in ipairs(grants) do
    local hi, lo = parse_limit(grant.amount)
    if hi == nil or type(grant.window_id) ~= "number" or type(grant.starts_at) ~= "number"
        or type(grant.expires_at) ~= "number" or grant.expires_at <= grant.starts_at
        or (grant.window ~= "day" and grant.window ~= "week" and grant.window ~= "month") then
      return failure("invalid_arguments")
    end
    if grant.starts_at <= now_ms and now_ms < grant.expires_at then
      if grant.window == "day" and daily_state == "current" and grant.window_id == day_window then
        daily_hi, daily_lo = add_amount(daily_hi, daily_lo, hi, lo)
      elseif grant.window == "week" and weekly_state == "current" and grant.window_id == week_window then
        weekly_hi, weekly_lo = add_amount(weekly_hi, weekly_lo, hi, lo)
      elseif grant.window == "month" and monthly_state == "current" and grant.window_id == month_window then
        monthly_hi, monthly_lo = add_amount(monthly_hi, monthly_lo, hi, lo)
      end
    end
  end
end

-- Provisional exposure never shares the expiring pending hash. It is added
-- to each current window, so moving to a new calendar window cannot free it.
local durable = redis.pcall("HMGET",KEYS[6],"version","amount","blocked")
if durable.err ~= nil or parse_safe_unsigned_integer(durable[1]) == nil then
  return {RESPONSE_VERSION,-1,"uninitialized_durable_cost_state",0,day_window,month_window}
end
local durable_hi,durable_lo = parse_amount(durable[2])
if durable_hi == nil or (durable[3]~="0" and durable[3]~="1") then return {RESPONSE_VERSION,-1,"malformed_durable_cost_state",0,day_window,month_window} end
if durable[3]=="1" then return {RESPONSE_VERSION,-1,"unsettled_durable_cost_state",0,day_window,month_window} end
daily_spent_hi,daily_spent_lo=add_amount(daily_spent_hi,daily_spent_lo,durable_hi,durable_lo)
weekly_spent_hi,weekly_spent_lo=add_amount(weekly_spent_hi,weekly_spent_lo,durable_hi,durable_lo)
monthly_spent_hi,monthly_spent_lo=add_amount(monthly_spent_hi,monthly_spent_lo,durable_hi,durable_lo)
total_spent_hi,total_spent_lo=add_amount(total_spent_hi,total_spent_lo,durable_hi,durable_lo)

-- Resetting a calendar window cannot make a permanent lifetime refusal
-- retryable. Check that case even if a shorter window is already exhausted.
local function accrued_refusal(window, ttl)
  if total_lifetime and total_state == "current" then
    if compare_amount(total_spent_hi, total_spent_lo, total_hi, total_lo) > (verify and 0 or -1) then
      return {RESPONSE_VERSION, 0, "total_cost", 0, day_window, month_window}
    end
    if priced then
      local alone_hi, alone_lo = add_amount(total_spent_hi, total_spent_lo, amount_hi, amount_lo)
      if compare_amount(alone_hi, alone_lo, total_hi, total_lo) > 0 then
        return {RESPONSE_VERSION, 0, "total_cost_estimate", 0, day_window, month_window}
      end
    end
  end
  return {RESPONSE_VERSION, 0, window, ttl, day_window, month_window}
end

if daily_state == "current" and compare_amount(daily_spent_hi, daily_spent_lo, daily_hi, daily_lo) > (verify and 0 or -1) then
  return accrued_refusal("daily_cost", day_ttl)
end
if monthly_state == "current" and compare_amount(monthly_spent_hi, monthly_spent_lo, monthly_hi, monthly_lo) > (verify and 0 or -1) then
  return accrued_refusal("monthly_cost", month_ttl)
end
if weekly_state == "current" and compare_amount(weekly_spent_hi, weekly_spent_lo, weekly_hi, weekly_lo) > (verify and 0 or -1) then
  return accrued_refusal("weekly_cost", week_ttl)
end
if total_state == "current" and compare_amount(total_spent_hi, total_spent_lo, total_hi, total_lo) > (verify and 0 or -1) then
  return {RESPONSE_VERSION, 0, "total_cost", total_lifetime and 0 or total_ttl, day_window, month_window}
end

-- Only authoritative snapshots may initialize a window. Missing state can
-- also mean eviction or data loss, even while Valkey itself is reachable.
if daily_hi ~= nil and daily_state ~= "current" then
  return {RESPONSE_VERSION, -1, "uninitialized_daily_cost_state", 0, day_window, month_window}
end
if monthly_hi ~= nil and monthly_state ~= "current" then
  return {RESPONSE_VERSION, -1, "uninitialized_monthly_cost_state", 0, day_window, month_window}
end
if weekly_hi ~= nil and weekly_state ~= "current" then
  return {RESPONSE_VERSION, -1, "uninitialized_weekly_cost_state", 0, day_window, month_window}
end
if total_hi ~= nil and total_state ~= "current" then
  return {RESPONSE_VERSION, -1, "uninitialized_total_cost_state", 0, day_window, month_window}
end

if read_only then
  local held_hi, held_lo = pending_total(KEYS[3], KEYS[4], now_ms, true)
  local daily_total_hi, daily_total_lo = add_amount(daily_spent_hi, daily_spent_lo, held_hi, held_lo)
  if daily_hi ~= nil and compare_amount(daily_total_hi, daily_total_lo, daily_hi, daily_lo) > (verify and 0 or -1) then
    return {RESPONSE_VERSION, 0, "daily_cost", math.min(day_ttl, PENDING_RETRY_MS), day_window, month_window}
  end
  local monthly_total_hi, monthly_total_lo = add_amount(monthly_spent_hi, monthly_spent_lo, held_hi, held_lo)
  if monthly_hi ~= nil and compare_amount(monthly_total_hi, monthly_total_lo, monthly_hi, monthly_lo) > (verify and 0 or -1) then
    return {RESPONSE_VERSION, 0, "monthly_cost", math.min(month_ttl, PENDING_RETRY_MS), day_window, month_window}
  end
  local weekly_total_hi, weekly_total_lo = add_amount(weekly_spent_hi, weekly_spent_lo, held_hi, held_lo)
  if weekly_hi ~= nil and compare_amount(weekly_total_hi, weekly_total_lo, weekly_hi, weekly_lo) > (verify and 0 or -1) then
    return {RESPONSE_VERSION, 0, "weekly_cost", math.min(week_ttl, PENDING_RETRY_MS), day_window, month_window}
  end
  local total_total_hi, total_total_lo = add_amount(total_spent_hi, total_spent_lo, held_hi, held_lo)
  if total_hi ~= nil and compare_amount(total_total_hi, total_total_lo, total_hi, total_lo) > (verify and 0 or -1) then
    return {RESPONSE_VERSION, 0, "total_cost", math.min(total_ttl, PENDING_RETRY_MS), day_window, month_window}
  end
  return {RESPONSE_VERSION, 1, "ok", 0, day_window, month_window}
end

-- A priced request must fit beside what is already spent and what requests in
-- flight may still spend. Retiring expired leases is the only write a
-- rejection makes, and it changes no balance.
local held_hi, held_lo = 0, 0
if priced then
  held_hi, held_lo = pending_total(KEYS[3], KEYS[4], now_ms)
  -- Repeated deliveries never charge a lease twice. A larger estimate must
  -- fit beside the other leases before replacing this lease's amount. A lapsed
  -- lease outside the bounded sweep is retired and reserved afresh.
  local recorded = redis.call("ZSCORE", KEYS[4], ARGV[4])
  if recorded ~= false then
    local prior_hi, prior_lo = parse_amount(redis.call("HGET", KEYS[3], ARGV[4]))
    if prior_hi == nil then
      return failure("invalid_pending_amount")
    end
    if tonumber(recorded) > now_ms then
      if compare_amount(amount_hi, amount_lo, prior_hi, prior_lo) <= 0 then
        return {RESPONSE_VERSION, 1, "ok", 0, day_window, month_window}
      end
    else
      release_lease(KEYS[3], KEYS[4], ARGV[4])
    end
    held_hi, held_lo = sub_amount(held_hi, held_lo, prior_hi, prior_lo)
  end
  local pending_hi, pending_lo = held_hi, held_lo
  held_hi, held_lo = add_amount(pending_hi, pending_lo, amount_hi, amount_lo)

  -- How long to wait before a window that cannot hold the request may admit it,
  -- or nil when it can. Waiting only helps when in-flight reservations are what
  -- stands in the way: spent plus this request alone would still fit.
  local function wait_for(limit_hi, limit_lo, spent_hi, spent_lo, window_ttl, permanent)
    local total_hi, total_lo = add_amount(spent_hi, spent_lo, held_hi, held_lo)
    if compare_amount(total_hi, total_lo, limit_hi, limit_lo) <= 0 then
      return nil
    end
    local alone_hi, alone_lo = add_amount(spent_hi, spent_lo, amount_hi, amount_lo)
    if compare_amount(alone_hi, alone_lo, limit_hi, limit_lo) <= 0 then
      return math.min(window_ttl, PENDING_RETRY_MS)
    end
    if permanent then
      return 0
    end
    return window_ttl
  end
  -- The request is admitted only when every refusing window clears, so the hint
  -- is the longest wait of them, reported under the window that sets it.
  local refused, retry = nil, 0
  if daily_hi ~= nil then
    local wait = wait_for(daily_hi, daily_lo, daily_spent_hi, daily_spent_lo, day_ttl)
    if wait ~= nil then
      refused, retry = "daily_cost", wait
    end
  end
  if monthly_hi ~= nil then
    local wait = wait_for(monthly_hi, monthly_lo, monthly_spent_hi, monthly_spent_lo, month_ttl)
    if wait ~= nil and (refused == nil or wait > retry) then
      refused, retry = "monthly_cost", wait
    end
  end
  if weekly_hi ~= nil then
    local wait = wait_for(weekly_hi, weekly_lo, weekly_spent_hi, weekly_spent_lo, week_ttl)
    if wait ~= nil and (refused == nil or wait > retry) then
      refused, retry = "weekly_cost", wait
    end
  end
  if total_hi ~= nil then
    local wait = wait_for(total_hi, total_lo, total_spent_hi, total_spent_lo, total_ttl, total_lifetime)
    if wait ~= nil and (refused == nil or wait == 0 or wait > retry) then
      refused, retry = "total_cost", wait
    end
  end
  if refused ~= nil then
    -- The suffix says the budget is not spent but cannot hold this request beside
    -- what is, which is not the refusal an exhausted budget makes above.
    return {RESPONSE_VERSION, 0, refused .. "_estimate", retry, day_window, month_window}
  end
end

if daily_hi ~= nil and redis.call("PTTL", KEYS[1]) < 1 then
  redis.call("PEXPIRE", KEYS[1], day_ttl)
end
if monthly_hi ~= nil and redis.call("PTTL", KEYS[2]) < 1 then
  redis.call("PEXPIRE", KEYS[2], month_ttl)
end
if weekly_hi ~= nil and redis.call("PTTL", KEYS[5]) < 1 then
  redis.call("PEXPIRE", KEYS[5], week_ttl)
end
if total_hi ~= nil and total_ttl <= 3650 * 86400 * 1000 and redis.call("PTTL", KEYS[7]) < 1 then
  redis.call("PEXPIRE", KEYS[7], total_ttl)
end
if priced then
  local expires_ms = now_ms + lease_ttl
  store_lease(KEYS[3], KEYS[4], ARGV[4], amount_hi, amount_lo, held_hi, held_lo, expires_ms, false)
  outlive(KEYS[3], KEYS[4], expires_ms, now_ms)
end

return {RESPONSE_VERSION, 1, "ok", 0, day_window, month_window}
