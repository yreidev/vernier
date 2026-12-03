import { useCallback, useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { Toast } from "@heroui/react";
import { ThemeProvider } from "./lib/theme";
import { AuthProvider } from "./lib/auth";
import { router } from "./router";

export function App() {
  const [queryClient] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: {
            retry: 1,
            refetchOnWindowFocus: false,
            staleTime: 5_000,
          },
        },
      }),
  );

  const handleUnauthorized = useCallback(() => {
    void router.navigate({ to: "/login", replace: true });
  }, []);

  return (
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <AuthProvider onUnauthorized={handleUnauthorized}>
          <Toast.Provider placement="bottom end" width={400} />
          <RouterProvider router={router} />
        </AuthProvider>
      </ThemeProvider>
    </QueryClientProvider>
  );
}
