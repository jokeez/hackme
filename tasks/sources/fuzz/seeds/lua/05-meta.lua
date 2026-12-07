local mt = setmetatable({}, {__index = function() return 0 end})
print(mt.anything)
