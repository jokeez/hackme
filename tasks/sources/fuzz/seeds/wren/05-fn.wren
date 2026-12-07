var fib = Fn.new { |n| n < 2 ? n : null }
System.print(fib.call(5))
