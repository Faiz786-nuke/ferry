import { Transform, Type } from "class-transformer";
import { ArrayMaxSize, IsArray, IsDateString, IsIn, IsInt, IsNumber, IsOptional, IsString, Length, Matches, Max, MaxLength, Min } from "class-validator";

export class NewBook {
  @Matches(/^\d{13}$/) isbn: string;
  @IsString() @Length(1, 200) title: string;
  @IsString() @Length(2, 80) author: string;
  @IsOptional() @IsInt() @Min(0) @Max(100) copies?: number;
  @IsNumber({ maxDecimalPlaces: 2 }) @Min(0) @Max(9999) price: number;
  @IsOptional() @IsDateString({ strict: true }) published?: string;
  @IsOptional() @IsArray() @ArrayMaxSize(4) @IsString({ each: true }) @MaxLength(20, { each: true }) topics?: string[];
}

export class BookQuery {
  @IsOptional() @IsString() search?: string;
  @IsOptional() @IsString() topic?: string;
  @IsOptional() @Type(() => Number) @IsInt() @Min(1) page: number = 1;
  @IsOptional() @IsIn(["title", "price"]) sort: "title" | "price" = "title";
  @IsOptional() @Transform(({ value }) => value === "true" || value === "1") free?: boolean;
}

export class ChangedBook {
  @IsOptional() @IsString() @Length(1, 200) title?: string;
  @IsOptional() @IsInt() @Min(0) @Max(100) copies?: number;
  @IsOptional() @IsNumber({ maxDecimalPlaces: 2 }) @Min(0) @Max(9999) price?: number;
}
