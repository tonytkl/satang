resource "aws_lambda_function" "this" {
  function_name = var.function_name
  role          = var.lambda_role_arn
  runtime       = "provided.al2023"
  handler       = "bootstrap"
  filename      = var.artifact_path
  timeout       = var.timeout

  source_code_hash = filebase64sha256(var.artifact_path)

  environment {
    variables = merge(
      {
        TABLE_NAME  = var.table_name
        ENVIRONMENT = lower(var.environment)
      },
      lower(var.environment) == "local" ? {
        LOCAL_USER_ID         = "local-user"
        AWS_DYNAMODB_ENDPOINT = "http://host.docker.internal:8000"
      } : {}
    )
  }
}
