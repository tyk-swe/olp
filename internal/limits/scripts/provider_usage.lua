-- Report live quota usage without turning malformed counters into idle zeros.
-- KEYS: stable rate hash, concurrency zset (same cluster hash tag).
local t = redis.call("TIME")
local w = math.floor(tonumber(t[1]) / 60)
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local r = redis.call("HMGET", KEYS[1], "window", "rpm", "tpm", "itpm", "otpm")
local rpm, tpm, itpm, otpm = 0, 0, 0, 0
if r[1] ~= false or r[2] ~= false or r[3] ~= false then
  local window = parse_safe_unsigned_integer(r[1])
  local requests, tokens = parse_safe_unsigned_integer(r[2]), parse_safe_unsigned_integer(r[3])
  local input = r[4] == false and 0 or parse_safe_unsigned_integer(r[4])
  local output = r[5] == false and 0 or parse_safe_unsigned_integer(r[5])
  if window == nil or requests == nil or tokens == nil or input == nil or output == nil or window > w then
    return redis.error_reply("invalid rate state")
  end
  if window == w then rpm, tpm, itpm, otpm = requests, tokens, input, output end
end
return {rpm, tpm, redis.call("ZCOUNT", KEYS[2], "(" .. now, "+inf"), itpm, otpm}
