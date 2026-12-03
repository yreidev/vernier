import { useEffect, useState, type FormEvent } from "react";
import {
  Alert,
  Button,
  Card,
  InputGroup,
  Label,
  TextField,
  toast,
} from "@heroui/react";
import { Eye, EyeSlash, Lock, Moon, Sun } from "@gravity-ui/icons";
import { useAuth } from "../lib/auth";
import { useTheme } from "../lib/theme";
import { ApiRequestError } from "../api/client";
import { VernierLogo } from "../components/common/VernierLogo";

export interface LoginPageProps {
  onLoginSuccess: () => void;
}

export function LoginPage({ onLoginSuccess }: LoginPageProps) {
  const { authenticated, isLoggingIn, login } = useAuth();
  const { theme, toggleTheme } = useTheme();
  const [password, setPassword] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  useEffect(() => {
    if (authenticated) {
      onLoginSuccess();
    }
  }, [authenticated, onLoginSuccess]);

  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setErrorMsg(null);
    const trimmed = password.trim();
    if (!trimmed) {
      setErrorMsg("请输入管理员密码");
      return;
    }

    try {
      const res = await login(trimmed);
      if (res.authenticated) {
        toast.success("欢迎回到 Vernier 控制台");
        onLoginSuccess();
      } else {
        setErrorMsg("登录未能建立有效会话，请重试");
      }
    } catch (err) {
      if (err instanceof ApiRequestError) {
        setErrorMsg(err.status === 401 ? "管理员密码不正确，请重新输入" : err.message);
      } else {
        setErrorMsg("无法连接至网关服务，请检查服务是否运行");
      }
    }
  };

  return (
    <div className="relative flex min-h-screen items-center justify-center bg-background p-4">
      <div className="absolute top-4 right-4">
        <Button
          isIconOnly
          size="sm"
          variant="secondary"
          aria-label={theme === "dark" ? "切换浅色模式" : "切换深色模式"}
          onPress={toggleTheme}
        >
          {theme === "dark" ? <Sun className="size-4" /> : <Moon className="size-4" />}
        </Button>
      </div>

      <Card className="w-full max-w-[420px] border border-border/80 bg-surface p-6 shadow-md">
        <Card.Header className="flex flex-col items-center gap-3 pb-4 text-center">
          <VernierLogo className="size-14 drop-shadow-sm" label="Vernier" />
          <div className="space-y-1">
            <Card.Title className="text-xl font-semibold tracking-tight text-foreground">
              Vernier 管理控制台
            </Card.Title>
            <Card.Description className="text-sm text-muted">
              游标 · 智能转发与在线概率调度网关
            </Card.Description>
          </div>
        </Card.Header>

        <Card.Content>
          <form onSubmit={(e) => void handleSubmit(e)} className="flex flex-col gap-4">
            {errorMsg && (
              <Alert status="danger" role="alert">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>认证失败</Alert.Title>
                  <Alert.Description>{errorMsg}</Alert.Description>
                </Alert.Content>
              </Alert>
            )}

            <TextField
              fullWidth
              isRequired
              value={password}
              onChange={(val) => {
                setPassword(val);
                if (errorMsg) setErrorMsg(null);
              }}
            >
              <Label>管理员密码</Label>
              <InputGroup fullWidth variant="secondary">
                <InputGroup.Prefix>
                  <Lock className="size-4 text-muted" />
                </InputGroup.Prefix>
                <InputGroup.Input
                  type={showPassword ? "text" : "password"}
                  placeholder="请输入 Admin Password"
                  autoComplete="current-password"
                  autoFocus
                />
                <InputGroup.Suffix>
                  <Button
                    isIconOnly
                    size="sm"
                    variant="ghost"
                    type="button"
                    aria-label={showPassword ? "隐藏密码" : "显示密码"}
                    onPress={() => setShowPassword((prev) => !prev)}
                  >
                    {showPassword ? (
                      <EyeSlash className="size-4 text-muted" />
                    ) : (
                      <Eye className="size-4 text-muted" />
                    )}
                  </Button>
                </InputGroup.Suffix>
              </InputGroup>
            </TextField>

            <Button
              type="submit"
              variant="primary"
              fullWidth
              isPending={isLoggingIn}
              className="mt-1"
            >
              登录控制台
            </Button>
          </form>
        </Card.Content>

        <Card.Footer className="mt-4 justify-center border-t border-border/60 pt-4 text-center text-xs text-muted">
          使用 HttpOnly Cookie 会话认证 · 401 自动登出保护
        </Card.Footer>
      </Card>
    </div>
  );
}
