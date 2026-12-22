-- Sorted-set scores are the times (integer microseconds) at which buckets
-- would be full again. One atomic operation uses the Redis server's clock.
local key, id = KEYS[1], ARGV[1]
local interval, burst, max_clients = tonumber(ARGV[2]), tonumber(ARGV[3]), tonumber(ARGV[4])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])
local function integer(n) return string.format('%.0f', n) end
redis.call('ZREMRANGEBYSCORE', key, '-inf', integer(now))
local score = redis.call('ZSCORE', key, id)
if not score and redis.call('ZCARD', key) >= max_clients then
    -- Never evict an identity with outstanding debt to make room for others.
    local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
    return {0, math.max(1, math.ceil((tonumber(oldest[2]) - now) / 1000))}
end
local next_full = math.max(now, tonumber(score) or now) + interval
local excess = next_full - now - interval * burst
if excess > 0 then
    return {0, math.max(1, math.ceil(excess / 1000))}
end
redis.call('ZADD', key, integer(next_full), id)
-- An idle key can disappear only once every bucket would have refilled.
local latest = redis.call('ZRANGE', key, -1, -1, 'WITHSCORES')
redis.call('PEXPIRE', key, math.ceil((tonumber(latest[2]) - now) / 1000) + 1000)
return {1, 0}
