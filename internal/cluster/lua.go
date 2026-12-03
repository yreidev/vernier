package cluster

import "github.com/redis/go-redis/v9"

const (
	// DefaultLeaseTTLSeconds prevents stale leases from deadlocking capacity after a node crash.
	DefaultLeaseTTLSeconds = 60
	// DefaultRateWindowTTLSeconds keeps sliding-window hash keys alive for 2x the 60s window.
	DefaultRateWindowTTLSeconds = 120
)

// luaLeaseAcquire atomically prunes expired ZSET leases (score <= nowMs), optionally
// enforces a concurrency limit, inserts a new lease with score = nowMs + ttlMs,
// refreshes the key TTL, and returns {acquired (0|1), activeCount}.
//
// KEYS[1]: lease ZSET key
// ARGV[1]: unique lease member id
// ARGV[2]: nowMs (unix milliseconds)
// ARGV[3]: ttlMs (lease duration in milliseconds, e.g. 60000)
// ARGV[4]: limit (<= 0 means unlimited)
// ARGV[5]: enforceLimit (1 = reject if cur >= limit, 0 = always acquire)
const luaLeaseAcquireSrc = `
local nowMs = tonumber(ARGV[2])
local ttlMs = tonumber(ARGV[3])
local limit = tonumber(ARGV[4])
local enforce = tonumber(ARGV[5])
if ttlMs == nil or ttlMs <= 0 then
  ttlMs = 60000
end

redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', nowMs)
local cur = redis.call('ZCARD', KEYS[1])
if enforce == 1 and limit ~= nil and limit > 0 and cur >= limit then
  return {0, cur}
end

redis.call('ZADD', KEYS[1], nowMs + ttlMs, ARGV[1])
redis.call('PEXPIRE', KEYS[1], ttlMs + 5000)
return {1, cur + 1}
`

// luaLeaseRelease atomically removes a lease member, prunes expired leases, deletes
// the ZSET when empty, and returns the latest active lease count.
//
// KEYS[1]: lease ZSET key
// ARGV[1]: unique lease member id
// ARGV[2]: nowMs (unix milliseconds)
const luaLeaseReleaseSrc = `
local nowMs = tonumber(ARGV[2])
redis.call('ZREM', KEYS[1], ARGV[1])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', nowMs)
local cur = redis.call('ZCARD', KEYS[1])
if cur == 0 then
  redis.call('DEL', KEYS[1])
end
return cur
`

// luaSlidingRateReserve implements an atomic 60-bucket (1-second resolution) RPM/TPM
// sliding window stored in a single Redis Hash with 120s TTL. Each bucket field "0".."59"
// encodes "<epochSec>:<rpm>:<tpm>".
//
// KEYS[1]: sliding-window Hash key
// ARGV[1]: nowSec (unix seconds)
// ARGV[2]: rpmLimit (<= 0 unlimited)
// ARGV[3]: tpmLimit (<= 0 unlimited)
// ARGV[4]: estTokens (clamped >= 0)
// ARGV[5]: ttlSec (default 120)
//
// Returns: {ok (0|1), reason, currentRPM, currentTPM}
const luaSlidingRateReserveSrc = `
local nowSec = tonumber(ARGV[1])
local rpmLimit = tonumber(ARGV[2]) or 0
local tpmLimit = tonumber(ARGV[3]) or 0
local estTokens = tonumber(ARGV[4]) or 0
local ttlSec = tonumber(ARGV[5]) or 120
if estTokens < 0 then
  estTokens = 0
end
if ttlSec <= 0 then
  ttlSec = 120
end

local cutoff = nowSec - 60
local curRPM = 0
local curTPM = 0
local curField = tostring(((nowSec % 60) + 60) % 60)
local bucketRPM = 0
local bucketTPM = 0

local raw = redis.call('HGETALL', KEYS[1])
for i = 1, #raw, 2 do
  local field = raw[i]
  local val = raw[i + 1]
  local sep1 = string.find(val, ':', 1, true)
  if sep1 then
    local sep2 = string.find(val, ':', sep1 + 1, true)
    if sep2 then
      local ep = tonumber(string.sub(val, 1, sep1 - 1)) or 0
      local r = tonumber(string.sub(val, sep1 + 1, sep2 - 1)) or 0
      local t = tonumber(string.sub(val, sep2 + 1)) or 0
      if ep > cutoff and ep <= nowSec then
        curRPM = curRPM + r
        curTPM = curTPM + t
        if field == curField and ep == nowSec then
          bucketRPM = r
          bucketTPM = t
        end
      end
    end
  end
end

if rpmLimit > 0 and (curRPM + 1) > rpmLimit then
  return {0, 'rpm_limit_exceeded', curRPM, curTPM}
end
if tpmLimit > 0 and (curTPM >= tpmLimit or (estTokens > 0 and (curTPM + estTokens) > tpmLimit)) then
  return {0, 'tpm_limit_exceeded', curRPM, curTPM}
end

local nextRPM = bucketRPM + 1
local nextTPM = bucketTPM + estTokens
redis.call('HSET', KEYS[1], curField, tostring(nowSec) .. ':' .. tostring(nextRPM) .. ':' .. tostring(nextTPM))
redis.call('EXPIRE', KEYS[1], ttlSec)
return {1, '', curRPM + 1, curTPM + estTokens}
`

// luaSlidingRateReconcile atomically adjusts TPM counts after a request finishes by
// deltaTokens = actual - estimated. Negative deltas refund most recent active buckets
// first and clamp at zero so bucket counts never go negative.
//
// KEYS[1]: sliding-window Hash key
// ARGV[1]: nowSec (unix seconds)
// ARGV[2]: deltaTokens (signed integer)
// ARGV[3]: ttlSec (default 120)
const luaSlidingRateReconcileSrc = `
local nowSec = tonumber(ARGV[1])
local delta = tonumber(ARGV[2]) or 0
local ttlSec = tonumber(ARGV[3]) or 120
if delta == 0 then
  return 0
end
if ttlSec <= 0 then
  ttlSec = 120
end

local function parseBucket(val)
  if not val then
    return 0, 0, 0
  end
  local sep1 = string.find(val, ':', 1, true)
  if not sep1 then
    return 0, 0, 0
  end
  local sep2 = string.find(val, ':', sep1 + 1, true)
  if not sep2 then
    return 0, 0, 0
  end
  return tonumber(string.sub(val, 1, sep1 - 1)) or 0,
         tonumber(string.sub(val, sep1 + 1, sep2 - 1)) or 0,
         tonumber(string.sub(val, sep2 + 1)) or 0
end

if delta > 0 then
  local field = tostring(((nowSec % 60) + 60) % 60)
  local ep, r, t = parseBucket(redis.call('HGET', KEYS[1], field))
  if ep ~= nowSec then
    r = 0
    t = 0
  end
  redis.call('HSET', KEYS[1], field, tostring(nowSec) .. ':' .. tostring(r) .. ':' .. tostring(t + delta))
  redis.call('EXPIRE', KEYS[1], ttlSec)
  return 1
end

local refund = -delta
for offset = 0, 59 do
  if refund <= 0 then
    break
  end
  local sec = nowSec - offset
  local field = tostring(((sec % 60) + 60) % 60)
  local ep, r, t = parseBucket(redis.call('HGET', KEYS[1], field))
  if ep == sec and t > 0 then
    if t >= refund then
      t = t - refund
      refund = 0
    else
      refund = refund - t
      t = 0
    end
    redis.call('HSET', KEYS[1], field, tostring(sec) .. ':' .. tostring(r) .. ':' .. tostring(t))
  end
end
redis.call('EXPIRE', KEYS[1], ttlSec)
return 1
`

// luaPrefixAffinityPut writes or refreshes a chain of prefix affinity hashes atomically
// and resets the hit counter whenever ownership switches to a different keyID.
//
// KEYS[1..N]: affinity Hash keys for each prefix fingerprint (sharing the same {scopeID} hash tag)
// ARGV[1]: JSON metadata payload
// ARGV[2]: ttlSec
// ARGV[3]: nowSec (unix seconds)
// ARGV[4]: keyID
const luaPrefixAffinityPutSrc = `
local payload = ARGV[1]
local ttlSec = tonumber(ARGV[2]) or 1800
local nowSec = tonumber(ARGV[3]) or 0
local keyID = ARGV[4] or ''
if ttlSec <= 0 then
  ttlSec = 1800
end

for i = 1, #KEYS do
  local prevKey = redis.call('HGET', KEYS[i], 'key_id')
  if prevKey ~= keyID then
    redis.call('HSET', KEYS[i], 'hits', 0)
  end
  redis.call('HSET', KEYS[i], 'key_id', keyID, 'payload', payload, 'last_seen', nowSec)
  redis.call('EXPIRE', KEYS[i], ttlSec)
end
return #KEYS
`

// luaPrefixAffinityLookup scans candidate prefix affinity keys ordered from deepest to
// shallowest, returning the first (longest-prefix) match while incrementing hits and
// refreshing TTL.
//
// KEYS[1..N]: candidate affinity Hash keys ordered deepest -> shallowest
// ARGV[1]: nowSec (unix seconds)
// ARGV[2]: refreshTTLSec (> 0 refreshes key TTL on hit)
//
// Returns: {matched1BasedIndex, keyID, payloadJSON, prevLastSeenSec, hits} or nil.
const luaPrefixAffinityLookupSrc = `
local nowSec = tonumber(ARGV[1]) or 0
local refreshTTL = tonumber(ARGV[2]) or 0

for i = 1, #KEYS do
  local vals = redis.call('HMGET', KEYS[i], 'key_id', 'payload', 'last_seen')
  if vals[1] and vals[1] ~= '' then
    local prevSeen = tonumber(vals[3]) or nowSec
    local hits = redis.call('HINCRBY', KEYS[i], 'hits', 1)
    if refreshTTL > 0 then
      redis.call('EXPIRE', KEYS[i], refreshTTL)
    end
    return {i, vals[1], vals[2] or '', prevSeen, hits}
  end
end
return nil
`

var (
	luaLeaseAcquire         = redis.NewScript(luaLeaseAcquireSrc)
	luaLeaseRelease         = redis.NewScript(luaLeaseReleaseSrc)
	luaSlidingRateReserve   = redis.NewScript(luaSlidingRateReserveSrc)
	luaSlidingRateReconcile = redis.NewScript(luaSlidingRateReconcileSrc)
	luaPrefixAffinityPut    = redis.NewScript(luaPrefixAffinityPutSrc)
	luaPrefixAffinityLookup = redis.NewScript(luaPrefixAffinityLookupSrc)
)
