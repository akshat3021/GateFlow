-- Optional deterministic algorithm test: texlua internal/gateway/redis_limit_test.lua
-- This models only the Redis commands used by the script, not Redis itself.
local script = assert(loadfile('internal/gateway/redis_limit.lua'))
local now = 1797900000000000
local sets, expiry = {}, {}
redis = {}
function redis.call(cmd, key, a, b, c)
    if cmd == 'TIME' then return {math.floor(now / 1000000), now % 1000000} end
    local set = sets[key] or {}
    sets[key] = set
    if cmd == 'ZREMRANGEBYSCORE' then
        for id, score in pairs(set) do if score <= tonumber(b) then set[id] = nil end end
    elseif cmd == 'ZSCORE' then
        return set[a] or false
    elseif cmd == 'ZCARD' then
        local n = 0
        for _ in pairs(set) do n = n + 1 end
        return n
    elseif cmd == 'ZADD' then
        set[b] = tonumber(a)
    elseif cmd == 'ZRANGE' then
        assert(c == 'WITHSCORES')
        local selected, score
        for id, value in pairs(set) do
            if not score or (a == 0 and value < score) or (a == -1 and value > score) then
                selected, score = id, value
            end
        end
        return {selected, score}
    elseif cmd == 'PEXPIRE' then
        expiry[key] = now + tonumber(a)*1000
    else
        error('unexpected command ' .. cmd)
    end
end
local function check(id, expected, retry)
    KEYS = {'shared'}
    ARGV = {id, '1000000', '2', '1'}
    local result = script()
    assert(result[1] == expected and result[2] == retry,
        string.format('id %s: expected %s/%s got %s/%s', id, expected, retry, result[1], result[2]))
end
check('a', 1, 0)
check('a', 1, 0)
check('a', 0, 1000)
check('b', 0, 2000)
now = now + 500000
check('a', 0, 500)
now = now + 500000
check('a', 1, 0)
check('b', 0, 2000)
now = now + 2000000
check('b', 1, 0)
assert(sets.shared.a == nil and sets.shared.b ~= nil)
assert(expiry.shared >= sets.shared.b)
print('PASS: burst, shared quota, retry, refill, identity cap, eviction and TTL')
