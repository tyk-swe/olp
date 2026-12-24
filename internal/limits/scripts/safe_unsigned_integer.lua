local MAX_SAFE_INTEGER_TEXT = "9007199254740991"

local function is_safe_unsigned_integer(raw)
  if type(raw) ~= "string" or string.match(raw, "^%d+$") == nil then
    return false
  end
  -- Fifteen digits or fewer always fit exactly.
  if #raw < 16 then
    return true
  end
  local normalized = string.gsub(raw, "^0+", "")
  if normalized == "" then
    normalized = "0"
  end
  if #normalized > #MAX_SAFE_INTEGER_TEXT
      or (#normalized == #MAX_SAFE_INTEGER_TEXT and normalized > MAX_SAFE_INTEGER_TEXT) then
    return false
  end
  return true
end

local function parse_safe_unsigned_integer(raw)
  if not is_safe_unsigned_integer(raw) then
    return nil
  end
  return tonumber(raw)
end
